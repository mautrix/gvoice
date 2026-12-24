// mautrix-gvoice - A Matrix-Google Voice puppeting bridge.
// Copyright (C) 2024 Tulir Asokan
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

package connector

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/emersion/go-vcard"
	"github.com/rs/zerolog"
	"go.mau.fi/util/exfmt"
	"go.mau.fi/util/exmime"
	"google.golang.org/protobuf/proto"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"
	"maunium.net/go/mautrix/bridgev2/status"
	"maunium.net/go/mautrix/event"

	"go.mau.fi/mautrix-gvoice/pkg/libgv"
	"go.mau.fi/mautrix-gvoice/pkg/libgv/gvproto"
)

const (
	BackgroundRefreshInterval = 15 * time.Minute
	MinRefreshInterval        = 10 * time.Second
	MinRefreshBurstCount      = 5
	RefreshDelay              = 500 * time.Millisecond
)

var _ bridgev2.BackfillingNetworkAPI = (*GVClient)(nil)

type gvBackfillData struct {
	thread    *gvproto.Thread
	err       error
	expected  bool
	completed bool
}

func isNewMessages(evt *libgv.RealtimeEvent) bool {
	w := evt.GetDataWrapper()
	if len(w) == 0 || len(w[0].GetData()) == 0 {
		return false
	}
	d := w[0].GetData()[0].GetEvent().GetSub2().GetData()
	if len(d) == 0 {
		return false
	}
	return bytes.HasPrefix(d[0].GetUnknownBytes(), []byte("["))
}

func (gc *GVClient) handleRealtimeEvent(ctx context.Context, rawEvt any) {
	switch evt := rawEvt.(type) {
	case *libgv.CookieChanged:
		gc.saveCookies(ctx)
	case *libgv.RealtimeConnected:
		gc.UserLogin.BridgeState.Send(status.BridgeState{StateEvent: status.StateConnected})
		go func() {
			gc.wakeupMessageFetcher <- struct{}{}
			zerolog.Ctx(ctx).Debug().Msg("Woke up message fetcher from connected event")
		}()
	case *libgv.RealtimeEvent:
		if isNewMessages(evt) {
			select {
			case gc.wakeupMessageFetcher <- struct{}{}:
				zerolog.Ctx(ctx).Debug().Msg("Woke up message fetcher from realtime event")
			default:
			}
		}
	}
}

func (gc *GVClient) saveCookies(ctx context.Context) {
	gc.cookieSaveLock.Lock()
	defer gc.cookieSaveLock.Unlock()
	if gc.UserLogin.Client != gc {
		zerolog.Ctx(ctx).Debug().Msg("Not saving cookies of a client that is no longer active")
		return
	}
	cookies := gc.Client.GetCookies()
	if missing := slices.DeleteFunc(slices.Clone(requiredCookies), func(name string) bool {
		return cookies[name] != ""
	}); len(missing) > 0 {
		zerolog.Ctx(ctx).Warn().Strs("missing_cookies", missing).Msg("Not saving cookies as required cookies were removed")
		return
	}
	gc.UserLogin.Metadata.(*UserLoginMetadata).Cookies = cookies
	err := gc.UserLogin.Save(ctx)
	if err != nil {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to save cookies")
	}
}

func (gc *GVClient) fetchNewMessagesLoop(ctx context.Context) {
	ctxDone := ctx.Done()
	ticker := time.NewTicker(BackgroundRefreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-gc.wakeupMessageFetcher:
		case <-ticker.C:
		case <-ctxDone:
			zerolog.Ctx(ctx).Debug().Msg("Stopping message fetcher loop")
			return
		}
		time.Sleep(RefreshDelay)
		err := gc.fetchEventsLimiter.Wait(ctx)
		if err != nil {
			zerolog.Ctx(ctx).Debug().Err(err).Msg("Failed to wait for ratelimiter")
			return
		}
		go func() {
			if err := gc.fetchNewMessages(ctx, ""); err != nil {
				zerolog.Ctx(ctx).Err(err).Msg("Failed to fetch new messages")
			}
		}()
	}
}

func (gc *GVClient) fetchNewMessages(ctx context.Context, targetThreadID string) error {
	gc.fetchEventsLock.Lock()
	defer gc.fetchEventsLock.Unlock()
	zerolog.Ctx(ctx).Debug().Msg("Fetching new messages")
	resp, err := gc.Client.ListThreads(ctx, gvproto.ThreadFolder_ALL_THREADS, "", "")
	if err != nil {
		if libgv.IsAuthError(err) && ctx.Err() == nil {
			gc.sendBadCredentials(err)
		}
		return fmt.Errorf("failed to list threads: %w", err)
	}
	var errs []error
	meta := gc.UserLogin.Metadata.(*UserLoginMetadata)
	if !meta.ThreadSyncDone && !gc.Main.Bridge.Background && gc.threadSyncStarted.CompareAndSwap(false, true) {
		go gc.syncOlderThreads(ctx, resp)
	}
	if targetThreadID != "" && !slices.ContainsFunc(resp.Threads, func(thread *gvproto.Thread) bool {
		return thread.ID == targetThreadID
	}) {
		target, err := gc.Client.GetThread(ctx, targetThreadID, 100, "")
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to fetch pushed thread: %w", err))
		} else if target.Thread != nil {
			resp.Threads = append(resp.Threads, target.Thread)
		}
	}
	return errors.Join(append(errs, gc.handleThreads(ctx, resp.Threads)...)...)
}

func (gc *GVClient) handleThreads(ctx context.Context, threads []*gvproto.Thread) (errs []error) {
threadLoop:
	for _, thread := range threads {
		if len(thread.Messages) == 0 {
			continue
		}
		lastMessageTS := time.UnixMilli(thread.Messages[0].Timestamp)
		portalKey := gc.makeThreadPortalKey(thread)
		prevMsg, ok := gc.lastEvents[thread.ID]
		wasUnread := gc.unreadThreads[thread.ID]
		if ok {
			gc.syncDMBlock(ctx, portalKey, thread)
		}
		if !ok && string(portalKey.ID) != thread.ID && gc.isMessageBridged(ctx, thread.Messages[0]) {
			// Call threads bridged before they were merged into the SMS portal stay where they are
			gc.lastEvents[thread.ID] = lastMessageTS
			continue
		} else if !ok && string(portalKey.ID) != thread.ID && !lastMessageTS.After(gc.portalLatest[portalKey]) {
			gc.lastEvents[thread.ID] = lastMessageTS
			continue
		} else if !ok {
			config := gc.Main.Bridge.Config.Backfill
			backfill := &gvBackfillData{
				thread:   thread,
				expected: config.Enabled && (config.MaxInitialMessages > 0 || config.MaxCatchupMessages > 0),
			}
			result := gc.Main.Bridge.QueueRemoteEvent(gc.UserLogin, &simplevent.ChatResync{
				EventMeta: simplevent.EventMeta{
					Type:         bridgev2.RemoteEventChatResync,
					PortalKey:    portalKey,
					CreatePortal: true,
				},
				BundledBackfillData: backfill,
				GetChatInfoFunc: func(ctx context.Context, portal *bridgev2.Portal) (*bridgev2.ChatInfo, error) {
					if portal.MXID == "" {
						backfill.expected = config.Enabled && !gc.Main.Bridge.Background && config.MaxInitialMessages > 0
					}
					return gc.wrapChatInfo(ctx, thread), nil
				},
				CheckNeedsBackfillFunc: func(_ context.Context, latest *database.Message) (bool, error) {
					limit := config.MaxCatchupMessages
					if latest == nil {
						limit = config.MaxInitialMessages
					} else {
						prevMsg = latest.Timestamp
					}
					backfill.expected = limit > 0 && (latest == nil || lastMessageTS.After(latest.Timestamp))
					return backfill.expected, nil
				},
			})
			if !result.Success || result.Error != nil {
				errs = append(errs, fmt.Errorf("failed to resync chat %s: %w", thread.ID, result.Error))
				continue
			}
			if result.Queued || backfill.completed {
				gc.markThreadHandled(thread, portalKey, lastMessageTS)
				continue
			}
			if backfill.err != nil {
				errs = append(errs, fmt.Errorf("failed to backfill chat %s: %w", thread.ID, backfill.err))
				continue
			} else if backfill.expected && !backfill.completed {
				errs = append(errs, fmt.Errorf("backfill did not complete for chat %s", thread.ID))
				continue
			}
		}
		for _, msg := range slices.Backward(thread.Messages) {
			ts, txnID, sender := gc.getMessageMeta(msg)
			if !ts.After(prevMsg) {
				continue
			}
			result := gc.Main.Bridge.QueueRemoteEvent(gc.UserLogin, &simplevent.Message[*gvproto.Message]{
				EventMeta: simplevent.EventMeta{
					Type: bridgev2.RemoteEventMessage,
					LogContext: func(c zerolog.Context) zerolog.Context {
						return c.
							Str("thread_id", thread.ID).
							Int64("timestamp", msg.Timestamp).
							Int64("txn_id", msg.TransactionID).
							Str("top_level_sender", msg.GetContact().GetPhoneNumber()).
							Str("mms_sender", msg.GetMMS().GetSenderPhoneNumber())
					},
					PortalKey:   portalKey,
					Sender:      sender,
					Timestamp:   ts,
					StreamOrder: msg.Timestamp,
				},
				ConvertMessageFunc: gc.makeMessageConverter(thread.ID),
				Data:               msg,
				ID:                 networkid.MessageID(msg.ID),
				TransactionID:      txnID,
			})
			if !result.Success || result.Error != nil {
				errs = append(errs, fmt.Errorf("failed to handle message %s in chat %s: %w", msg.ID, thread.ID, result.Error))
				continue threadLoop
			}
		}
		if wasUnread && thread.Read {
			gc.Main.Bridge.QueueRemoteEvent(gc.UserLogin, &simplevent.Receipt{
				EventMeta: simplevent.EventMeta{
					Type:      bridgev2.RemoteEventReadReceipt,
					PortalKey: portalKey,
					Sender:    bridgev2.EventSender{IsFromMe: true},
				},
				LastTarget: networkid.MessageID(thread.Messages[0].ID),
				ReadUpTo:   lastMessageTS,
			})
		}
		gc.markThreadHandled(thread, portalKey, lastMessageTS)
	}
	return errs
}

func (gc *GVClient) markThreadHandled(thread *gvproto.Thread, portalKey networkid.PortalKey, lastMessageTS time.Time) {
	gc.lastEvents[thread.ID] = lastMessageTS
	gc.unreadThreads[thread.ID] = !thread.Read
	if lastMessageTS.After(gc.portalLatest[portalKey]) {
		gc.portalLatest[portalKey] = lastMessageTS
	}
}

func (gc *GVClient) syncDMBlock(ctx context.Context, portalKey networkid.PortalKey, thread *gvproto.Thread) {
	if len(thread.PhoneNumbers) != 1 {
		return
	}
	blocked := isDMBlocked(thread)
	portal, err := gc.Main.Bridge.GetExistingPortalByKey(ctx, portalKey)
	if err != nil {
		zerolog.Ctx(ctx).Err(err).Str("thread_id", thread.ID).Msg("Failed to get portal to sync block status")
		return
	} else if portal == nil || portal.MXID == "" || portal.UserBlocked == blocked {
		return
	}
	gc.Main.Bridge.QueueRemoteEvent(gc.UserLogin, &simplevent.ChatInfoChange{
		EventMeta: simplevent.EventMeta{
			Type:      bridgev2.RemoteEventChatInfoChange,
			PortalKey: portalKey,
		},
		ChatInfoChange: &bridgev2.ChatInfoChange{
			ChatInfo: &bridgev2.ChatInfo{UserBlocked: &blocked},
		},
	})
}

func (gc *GVClient) syncOlderThreads(ctx context.Context, firstPage *gvproto.RespListThreads) {
	defer gc.threadSyncStarted.Store(false)
	log := zerolog.Ctx(ctx).With().Str("action", "sync older threads").Logger()
	meta := gc.UserLogin.Metadata.(*UserLoginMetadata)
	limit := gc.Main.Config.InitialThreadSyncCount
	if meta.ThreadSyncToken == "" {
		meta.ThreadSyncCount = len(firstPage.Threads)
		meta.ThreadSyncToken = firstPage.PaginationToken
	}
	for first := true; meta.ThreadSyncToken != "" && (limit < 0 || meta.ThreadSyncCount < limit); first = false {
		if !first {
			select {
			case <-time.After(gc.Main.Config.ThreadSyncPageDelay):
			case <-ctx.Done():
				return
			}
		}
		page, err := gc.Client.ListThreads(ctx, gvproto.ThreadFolder_ALL_THREADS, meta.ThreadSyncToken, "")
		if err != nil {
			log.Err(err).Msg("Failed to list older threads")
			return
		}
		gc.fetchEventsLock.Lock()
		err = errors.Join(gc.handleThreads(ctx, page.Threads)...)
		gc.fetchEventsLock.Unlock()
		if err != nil {
			log.Err(err).Msg("Failed to sync some older threads")
		}
		meta.ThreadSyncCount += len(page.Threads)
		meta.ThreadSyncToken = page.PaginationToken
		if len(page.Threads) == 0 {
			meta.ThreadSyncToken = ""
		}
		if err = gc.UserLogin.Save(ctx); err != nil {
			log.Err(err).Msg("Failed to save thread sync progress")
			return
		}
	}
	meta.ThreadSyncDone = true
	meta.ThreadSyncToken = ""
	if err := gc.UserLogin.Save(ctx); err != nil {
		log.Err(err).Msg("Failed to save thread sync completion")
	}
	log.Debug().Int("thread_count", meta.ThreadSyncCount).Msg("Finished syncing older threads")
}

func (gc *GVClient) isMessageBridged(ctx context.Context, msg *gvproto.Message) bool {
	existing, err := gc.Main.Bridge.DB.Message.GetFirstPartByID(ctx, gc.UserLogin.ID, networkid.MessageID(msg.ID))
	if err != nil {
		zerolog.Ctx(ctx).Err(err).Str("message_id", msg.ID).Msg("Failed to check if message is already bridged")
	}
	return existing != nil
}

func (gc *GVClient) FetchMessages(ctx context.Context, params bridgev2.FetchMessagesParams) (_ *bridgev2.FetchMessagesResponse, err error) {
	if params.Count <= 0 {
		return nil, fmt.Errorf("count must be positive")
	}
	var thread, ownThread *gvproto.Thread
	var messagesToConvert []*gvproto.Message
	var backfill *gvBackfillData
	switch data := params.BundledData.(type) {
	case *gvBackfillData:
		backfill = data
		thread = data.thread
		defer func() { backfill.err = err }()
	case *gvproto.Thread:
		thread = data
	}
	threadID := string(params.Portal.ID)
	if thread != nil {
		threadID = thread.ID
		messagesToConvert = thread.Messages
	}
	if params.Forward {
		if thread == nil {
			resp, err := gc.Client.GetThread(ctx, threadID, 100, "")
			if err != nil {
				return nil, fmt.Errorf("failed to fetch latest messages: %w", err)
			}
			thread = resp.Thread
			messagesToConvert = thread.Messages
		}
		didCutOff := false
		if params.AnchorMessage != nil {
			for i, msg := range messagesToConvert {
				if networkid.MessageID(msg.ID) == params.AnchorMessage.ID || !time.UnixMilli(msg.Timestamp).After(params.AnchorMessage.Timestamp) {
					messagesToConvert = messagesToConvert[:i]
					didCutOff = true
					break
				}
			}
		}
		for len(messagesToConvert) < params.Count && !didCutOff && thread.PaginationToken != "" {
			resp, err := gc.Client.GetThread(ctx, threadID, 100, thread.PaginationToken)
			if err != nil {
				return nil, fmt.Errorf("failed to fetch messages: %w", err)
			}
			thread = resp.Thread
			messagesToConvert = append(messagesToConvert, thread.Messages...)
			if params.AnchorMessage != nil {
				for i, msg := range messagesToConvert {
					if networkid.MessageID(msg.ID) == params.AnchorMessage.ID || !time.UnixMilli(msg.Timestamp).After(params.AnchorMessage.Timestamp) {
						messagesToConvert = messagesToConvert[:i]
						didCutOff = true
						break
					}
				}
			}
		}
		if threadID != string(params.Portal.ID) {
			oldestCall := int64(math.MaxInt64)
			if len(messagesToConvert) > 0 {
				oldestCall = messagesToConvert[len(messagesToConvert)-1].Timestamp
			}
			ownThread, err = gc.fetchOwnMessagesAfter(ctx, params.Portal, params.AnchorMessage, oldestCall, params.Count)
			if err != nil {
				return nil, err
			}
			if ownThread.PaginationToken != "" && len(ownThread.Messages) > 0 {
				oldestOwn := ownThread.Messages[len(ownThread.Messages)-1].Timestamp
				if i := slices.IndexFunc(messagesToConvert, func(msg *gvproto.Message) bool {
					return msg.Timestamp < oldestOwn
				}); i >= 0 {
					zerolog.Ctx(ctx).Warn().
						Int("text_count", len(ownThread.Messages)).
						Int("call_count", len(messagesToConvert)).
						Int("calls_older_than_texts", len(messagesToConvert)-i).
						Msg("Too many texts to cover all calls in merged forward backfill, older texts between calls won't be bridged")
				}
			}
		}
	} else {
		paginationToken := string(params.Cursor)
		if paginationToken == "" {
			anchor, err := gc.getOldestOwnMessage(ctx, params.Portal, params.AnchorMessage)
			if err != nil {
				return nil, fmt.Errorf("failed to find backfill anchor: %w", err)
			} else if anchor == nil {
				return &bridgev2.FetchMessagesResponse{}, nil
			}
			paginationToken = strconv.FormatInt(anchor.Timestamp.UnixMilli(), 10)
		}
		for len(messagesToConvert) < params.Count && paginationToken != "" {
			resp, err := gc.Client.GetThread(ctx, threadID, 100, paginationToken)
			if thread == nil && libgv.IsNotFoundError(err) {
				zerolog.Ctx(ctx).Debug().Str("thread_id", threadID).Msg("Thread not found on Google Voice, no older messages to backfill")
				return &bridgev2.FetchMessagesResponse{}, nil
			} else if err != nil {
				return nil, fmt.Errorf("failed to fetch messages: %w", err)
			}
			thread = resp.Thread
			messagesToConvert = append(messagesToConvert, thread.Messages...)
			paginationToken = thread.PaginationToken
		}
		if thread == nil {
			return nil, fmt.Errorf("unexpected state: no thread")
		}
	}
	convertedMessages := gc.convertBackfillMessages(ctx, params.Portal, threadID, messagesToConvert)
	markRead := thread.Read
	if ownThread != nil && len(ownThread.Messages) > 0 {
		convertedMessages = append(convertedMessages, gc.convertBackfillMessages(ctx, params.Portal, string(params.Portal.ID), ownThread.Messages)...)
		slices.SortStableFunc(convertedMessages, func(a, b *bridgev2.BackfillMessage) int {
			return a.Timestamp.Compare(b.Timestamp)
		})
		markRead = markRead && ownThread.Read
	}
	var completeCallback func()
	if backfill != nil {
		completeCallback = func() { backfill.completed = true }
	}
	var cursor networkid.PaginationCursor
	if threadID == string(params.Portal.ID) {
		cursor = networkid.PaginationCursor(thread.PaginationToken)
	}
	return &bridgev2.FetchMessagesResponse{
		Messages:         convertedMessages,
		Cursor:           cursor,
		HasMore:          thread.PaginationToken != "",
		MarkRead:         markRead,
		CompleteCallback: completeCallback,
		// Merged threads may contain calls that were already bridged into their own portal
		AggressiveDeduplication: threadID != string(params.Portal.ID),
	}, nil
}

func (gc *GVClient) convertBackfillMessages(ctx context.Context, portal *bridgev2.Portal, threadID string, messages []*gvproto.Message) []*bridgev2.BackfillMessage {
	convertMessage := gc.makeMessageConverter(threadID)
	convertedMessages := make([]*bridgev2.BackfillMessage, len(messages))
	for i, msg := range messages {
		ts, txnID, sender := gc.getMessageMeta(msg)
		converted, _ := convertMessage(ctx, portal, gc.Main.Bridge.Bot, msg)
		convertedMessages[i] = &bridgev2.BackfillMessage{
			ConvertedMessage: converted,
			ID:               networkid.MessageID(msg.ID),
			Sender:           sender,
			TxnID:            txnID,
			Timestamp:        ts,
			StreamOrder:      msg.Timestamp,
		}
	}
	slices.Reverse(convertedMessages)
	return convertedMessages
}

const maxMergedOwnMessages = 500

func (gc *GVClient) fetchOwnMessagesAfter(ctx context.Context, portal *bridgev2.Portal, anchor *database.Message, until int64, count int) (*gvproto.Thread, error) {
	own := &gvproto.Thread{Read: true}
	limit := max(count, maxMergedOwnMessages)
	for {
		resp, err := gc.Client.GetThread(ctx, string(portal.ID), 100, own.PaginationToken)
		if libgv.IsNotFoundError(err) {
			return &gvproto.Thread{Read: true}, nil
		} else if err != nil {
			return nil, fmt.Errorf("failed to fetch messages of portal thread: %w", err)
		}
		own.Read = own.Read && resp.GetThread().GetRead()
		own.PaginationToken = resp.GetThread().GetPaginationToken()
		for _, msg := range resp.GetThread().GetMessages() {
			if anchor != nil && (networkid.MessageID(msg.ID) == anchor.ID || !time.UnixMilli(msg.Timestamp).After(anchor.Timestamp)) {
				own.PaginationToken = ""
				return own, nil
			}
			own.Messages = append(own.Messages, msg)
		}
		if own.PaginationToken == "" || len(own.Messages) >= limit ||
			(len(own.Messages) >= count && own.Messages[len(own.Messages)-1].Timestamp <= until) {
			return own, nil
		}
	}
}

func (gc *GVClient) getOldestOwnMessage(ctx context.Context, portal *bridgev2.Portal, oldest *database.Message) (*database.Message, error) {
	if oldest == nil || oldest.Metadata.(*MessageMetadata).ThreadID == "" {
		return oldest, nil
	}
	own := oldest
	err := gc.Main.Bridge.DB.Message.IterPortalMessages(ctx, portal.PortalKey).Iter(func(msg *database.Message) (bool, error) {
		if msg.Metadata.(*MessageMetadata).ThreadID == "" {
			own = msg
			return false, nil
		}
		return true, nil
	})
	return own, err
}

func (gc *GVClient) getMessageMeta(msg *gvproto.Message) (ts time.Time, txnID networkid.TransactionID, sender bridgev2.EventSender) {
	ts = time.UnixMilli(msg.Timestamp)
	switch msg.GetType() {
	case gvproto.Message_SMS_OUT, gvproto.Message_OUTGOING_CALL, gvproto.Message_OUTGOING_CALL_CANCELLED:
		sender.IsFromMe = true
	default:
		if msg.GetCoarseType() == gvproto.Message_CALL_TYPE_OUTGOING {
			sender.IsFromMe = true
		} else if senderNum := msg.GetMMS().GetSenderPhoneNumber(); senderNum != "" {
			sender.Sender = gc.makeUserID(senderNum)
		} else {
			sender.Sender = gc.makeUserID(msg.GetContact().GetPhoneNumber())
		}
	}
	if msg.TransactionID != 0 {
		txnID = networkid.TransactionID(strconv.FormatInt(msg.TransactionID, 10))
	}
	return
}

func (gc *GVClient) makeMessageConverter(threadID string) func(context.Context, *bridgev2.Portal, bridgev2.MatrixAPI, *gvproto.Message) (*bridgev2.ConvertedMessage, error) {
	return func(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, msg *gvproto.Message) (*bridgev2.ConvertedMessage, error) {
		converted, err := gc.convertMessage(ctx, portal, intent, msg)
		if converted != nil && threadID != string(portal.ID) {
			for _, part := range converted.Parts {
				part.DBMetadata = &MessageMetadata{ThreadID: threadID}
			}
		}
		return converted, err
	}
}

func (gc *GVClient) convertMessage(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, msg *gvproto.Message) (*bridgev2.ConvertedMessage, error) {
	if converted := convertGVVoicemailMessage(msg); converted != nil {
		gc.addVoicemailAudio(ctx, portal, intent, msg, converted.Parts[0].Content)
		return converted, nil
	}
	for _, converted := range []*bridgev2.ConvertedMessage{
		convertGVCallMessage(msg),
		convertGVMissedCallMessage(msg),
	} {
		if converted != nil {
			return converted, nil
		}
	}
	if msg.GetText() == "" && msg.GetMMS() == nil {
		logUnknownGVMessage(ctx, msg, "empty converted message body")
		return convertUnknownGVMessage(msg), nil
	}
	converted := gc.convertGVTextOrMMSMessage(ctx, portal, intent, msg)
	if converted == nil || isEmptyGVConvertedMessage(converted) {
		logUnknownGVMessage(ctx, msg, "converted empty text message")
		return convertUnknownGVMessage(msg), nil
	}
	return converted, nil
}

func (gc *GVClient) convertGVTextOrMMSMessage(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, msg *gvproto.Message) *bridgev2.ConvertedMessage {
	var content event.MessageEventContent
	output := &bridgev2.ConvertedMessage{
		Parts: []*bridgev2.ConvertedMessagePart{{
			Type:    event.EventMessage,
			Content: &content,
		}},
	}
	content.MsgType = event.MsgText
	if msg.MMS != nil {
		text := strings.TrimRight(msg.MMS.Text, "\r\n")
		if msg.MMS.Subject != "" {
			content.Body = fmt.Sprintf("**%s**", msg.MMS.Subject)
			content.FormattedBody = fmt.Sprintf("<strong>%s</strong>", event.TextToHTML(msg.MMS.Subject))
			content.Format = event.FormatHTML
			if text != "" {
				content.Body += "\n" + text
				content.FormattedBody += "<br>" + event.TextToHTML(text)
			}
		} else {
			content.Body = text
		}
		for i, att := range msg.MMS.Attachments {
			if i == 0 {
				gc.convertMedia(ctx, portal, intent, att, &content)
			} else {
				var anotherPart event.MessageEventContent
				gc.convertMedia(ctx, portal, intent, att, &anotherPart)
				output.Parts = append(output.Parts, &bridgev2.ConvertedMessagePart{
					ID:      networkid.PartID(strconv.Itoa(i)),
					Type:    event.EventMessage,
					Content: &anotherPart,
				})
			}
		}
	} else {
		content.Body = msg.Text
	}
	return output
}

func isEmptyGVConvertedMessage(msg *bridgev2.ConvertedMessage) bool {
	if msg == nil || len(msg.Parts) == 0 || msg.Parts[0] == nil || msg.Parts[0].Content == nil {
		return true
	}
	content := msg.Parts[0].Content
	return content.MsgType == event.MsgText && content.Body == "" && content.FormattedBody == ""
}

func (gc *GVClient) convertMedia(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, att *gvproto.Attachment, into *event.MessageEventContent) {
	if att.Status == gvproto.Attachment_NOT_SUPPORTED && att.MediaType != gvproto.Attachment_VCARD {
		addMediaFailure(into, "File type not supported by Google Voice")
		return
	}
	var data []byte
	var mimeType string
	var err error
	transcoded := att.MediaType == gvproto.Attachment_AUDIO || att.MediaType == gvproto.Attachment_VIDEO
	useDirectMedia := gc.Main.DirectMedia && att.MimeType != "" && !transcoded && att.MediaType != gvproto.Attachment_VCARD
	if !useDirectMedia {
		data, mimeType, err = gc.Client.DownloadAttachment(ctx, att)
		if err != nil {
			sizes := make([]string, len(att.Metadata))
			for i, meta := range att.Metadata {
				sizes[i] = meta.Size.String()
			}
			zerolog.Ctx(ctx).Err(err).
				Str("attachment_mime_type", att.MimeType).
				Stringer("attachment_status", att.Status).
				Stringer("attachment_media_type", att.MediaType).
				Strs("attachment_sizes", sizes).
				Msg("Failed to download attachment")
			addMediaFailure(into, "Failed to download attachment")
			return
		}
	}
	if att.MimeType != "" && (!transcoded || mimeType == "") {
		mimeType = att.MimeType
	}
	if mimeType == "" {
		mimeType = http.DetectContentType(data)
	}
	origMeta := &gvproto.Attachment_Metadata{}
	for _, meta := range slices.Concat(att.Metadata, att.GetVideoInfo().GetMetadata()) {
		if meta.Size == gvproto.Attachment_Metadata_ORIGINAL {
			origMeta = meta
			break
		} else if origMeta == nil || meta.Width > origMeta.Width {
			origMeta = meta
		}
	}
	prefix := strings.Split(mimeType, "/")[0]
	var msgtype event.MessageType
	switch prefix {
	case "image":
		msgtype = event.MsgImage
	case "audio":
		msgtype = event.MsgAudio
	case "video":
		msgtype = event.MsgVideo
	default:
		prefix = "file"
		msgtype = event.MsgFile
	}
	fileName := prefix + exmime.ExtensionFromMimetype(mimeType)
	if att.MediaType == gvproto.Attachment_VCARD {
		fileName = "contact.vcf"
		card, err := vcard.NewDecoder(bytes.NewReader(data)).Decode()
		if name := card.PreferredValue(vcard.FieldFormattedName); err == nil && name != "" {
			fileName = name + ".vcf"
		}
	}
	if useDirectMedia {
		mediaID := makeDirectMediaID(gc.UserLogin.ID, att)
		into.URL, into.File, err = portal.Bridge.GenerateContentURI(ctx, portal.MXID, mediaID)
	} else {
		into.URL, into.File, err = intent.UploadMedia(ctx, portal.MXID, data, fileName, mimeType)
	}
	if err != nil {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to reupload attachment")
		addMediaFailure(into, "Failed to reupload attachment")
		return
	}
	into.FileName = fileName
	into.MsgType = msgtype
	into.Info = &event.FileInfo{
		MimeType: mimeType,
		Width:    int(origMeta.Width),
		Height:   int(origMeta.Height),
		Size:     len(data),
	}
	duration := att.GetAudioInfo().GetDuration()
	if duration == nil {
		duration = att.GetVideoInfo().GetDuration()
	}
	if duration != nil {
		into.Info.Duration = int(time.Unix(duration.GetSeconds(), int64(duration.GetNanos())).UnixMilli())
	}
}

func addMediaFailure(into *event.MessageEventContent, message string) {
	if into.Body != "" {
		into.Body = fmt.Sprintf("%s\n\n%s", message, into.Body)
		if into.FormattedBody != "" {
			into.FormattedBody = fmt.Sprintf("<p>%s</p><p>%s</p>", message, into.FormattedBody)
		}
	} else {
		into.Body = message
		into.MsgType = event.MsgNotice
	}
}

func convertGVCallMessage(msg *gvproto.Message) *bridgev2.ConvertedMessage {
	if msg.GetText() != "" || msg.GetMMS() != nil {
		return nil
	}
	var body string
	switch msg.GetCoarseType() {
	case gvproto.Message_CALL_TYPE_INCOMING:
		if msg.GetType() != gvproto.Message_INCOMING_CALL {
			return nil
		}
		body = formatGVVoiceCallBody(msg.GetDurationSeconds())
	case gvproto.Message_CALL_TYPE_OUTGOING:
		switch msg.GetType() {
		case gvproto.Message_OUTGOING_CALL_CANCELLED:
			body = "Unanswered voice call"
		default:
			body = formatGVVoiceCallBody(msg.GetDurationSeconds())
		}
	case gvproto.Message_CALL_TYPE_RECORDED:
		if msg.GetType() != gvproto.Message_RECORDED_CALL {
			return nil
		}
		body = "Recorded voice call"
		if duration := formatGVCallDuration(msg.GetDurationSeconds()); duration != "" {
			body += " • " + duration
		}
	default:
		return nil
	}
	return &bridgev2.ConvertedMessage{
		Parts: []*bridgev2.ConvertedMessagePart{{
			Type: event.EventMessage,
			Content: &event.MessageEventContent{
				MsgType: event.MsgText,
				Body:    body,
				BeeperActionMessage: &event.BeeperActionMessage{
					Type:     event.BeeperActionMessageCall,
					CallType: event.BeeperActionMessageCallTypeVoice,
				},
			},
		}},
	}
}

func convertGVMissedCallMessage(msg *gvproto.Message) *bridgev2.ConvertedMessage {
	if msg.GetType() != gvproto.Message_MISSED_CALL || msg.GetCoarseType() != gvproto.Message_CALL_TYPE_MISSED {
		return nil
	}
	return &bridgev2.ConvertedMessage{
		Parts: []*bridgev2.ConvertedMessagePart{{
			Type: event.EventMessage,
			Content: &event.MessageEventContent{
				MsgType: event.MsgText,
				Body:    "Missed voice call",
				BeeperActionMessage: &event.BeeperActionMessage{
					Type:     event.BeeperActionMessageCall,
					CallType: event.BeeperActionMessageCallTypeVoice,
				},
			},
		}},
	}
}

func formatGVVoiceCallBody(durationSeconds float32) string {
	durationText := formatGVCallDuration(durationSeconds)
	if durationText == "" {
		return "Voice call"
	}
	return "Voice call • " + durationText
}

var gvCallDurationNames = map[time.Duration]exfmt.Pluralizer{
	time.Minute: exfmt.Pluralizable("min"),
	time.Second: exfmt.Pluralizable("sec"),
}

func formatGVCallDuration(durationSeconds float32) string {
	totalSeconds := int(durationSeconds + 0.5)
	if totalSeconds <= 0 {
		return ""
	}
	return exfmt.DurationCustom(
		time.Duration(totalSeconds)*time.Second,
		gvCallDurationNames,
		time.Minute,
		time.Second,
	)
}

func convertGVVoicemailMessage(msg *gvproto.Message) *bridgev2.ConvertedMessage {
	if msg.GetType() != gvproto.Message_VOICEMAIL || msg.GetCoarseType() != gvproto.Message_CALL_TYPE_VOICEMAIL {
		return nil
	}
	body := "Voicemail"
	if transcript := buildGVVoicemailTranscript(msg.GetTranscript()); transcript != "" {
		body += ": " + transcript
	} else if duration := formatGVCallDuration(msg.GetDurationSeconds()); duration != "" {
		body += " • " + duration
	}
	return &bridgev2.ConvertedMessage{
		Parts: []*bridgev2.ConvertedMessagePart{{
			Type: event.EventMessage,
			Content: &event.MessageEventContent{
				MsgType: event.MsgText,
				Body:    body,
			},
		}},
	}
}

func (gc *GVClient) addVoicemailAudio(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, msg *gvproto.Message, into *event.MessageEventContent) {
	data, mimeType, err := gc.Client.DownloadVoicemail(ctx, msg.GetID())
	if err != nil {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to download voicemail audio")
		return
	}
	if mimeType == "" {
		mimeType = http.DetectContentType(data)
	}
	if !strings.HasPrefix(mimeType, "audio/") {
		zerolog.Ctx(ctx).Warn().Str("mime_type", mimeType).Msg("Voicemail download didn't return audio")
		return
	}
	fileName := "voicemail" + exmime.ExtensionFromMimetype(mimeType)
	into.URL, into.File, err = intent.UploadMedia(ctx, portal.MXID, data, fileName, mimeType)
	if err != nil {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to reupload voicemail audio")
		return
	}
	durationMS := int(msg.GetDurationSeconds() * 1000)
	into.MsgType = event.MsgAudio
	into.FileName = fileName
	into.Info = &event.FileInfo{
		MimeType: mimeType,
		Size:     len(data),
		Duration: durationMS,
	}
	into.MSC1767Audio = &event.MSC1767Audio{Duration: durationMS}
}

func buildGVVoicemailTranscript(transcript *gvproto.Message_Transcript) string {
	if transcript == nil {
		return ""
	}
	var parts []string
	for _, token := range transcript.GetTokens() {
		text := strings.TrimSpace(decodeGVTranscriptToken(token.GetText()))
		if text == "" {
			continue
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, " ")
}

func decodeGVTranscriptToken(text []byte) string {
	if len(text) == 0 || !utf8.Valid(text) {
		return ""
	}
	return string(text)
}

func convertUnknownGVMessage(msg *gvproto.Message) *bridgev2.ConvertedMessage {
	extra := make(map[string]any)
	if data, err := proto.Marshal(msg); err == nil {
		encodedMsg := base64.StdEncoding.EncodeToString(data)
		if len(encodedMsg) < 16*1024 {
			extra["fi.mau.gvoice.unsupported_message_data"] = encodedMsg
		}
	}
	return &bridgev2.ConvertedMessage{
		Parts: []*bridgev2.ConvertedMessagePart{{
			Type: event.EventMessage,
			Content: &event.MessageEventContent{
				MsgType: event.MsgNotice,
				Body:    "Unknown message type, please view it on the Google Voice app",
			},
			Extra: extra,
		}},
	}
}

func logUnknownGVMessage(ctx context.Context, msg *gvproto.Message, reason string) {
	zerolog.Ctx(ctx).Warn().
		Str("reason", reason).
		Str("message_id", msg.GetID()).
		Str("message_type", msg.GetType().String()).
		Str("coarse_type", msg.GetCoarseType().String()).
		Str("text", msg.GetText()).
		Bool("has_mms", msg.GetMMS() != nil).
		Float32("duration_seconds", msg.GetDurationSeconds()).
		Bool("has_media_url", msg.GetMediaURL() != "").
		Bool("has_transcript", msg.GetTranscript() != nil).
		Str("transcript_status", msg.GetTranscriptStatus().String()).
		Bool("has_contact", msg.GetContact() != nil).
		Bool("is_artificial_error", msg.GetIsArtificialErrorMessage()).
		Msg("Encountered unknown Google Voice message")
}
