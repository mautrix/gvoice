// mautrix-gvoice - A Matrix-Google Voice puppeting bridge.
// Copyright (C) 2026 Tulir Asokan
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"

	"go.mau.fi/mautrix-gvoice/pkg/libgv/gvproto"
)

// Google Voice has no reactions, so reactions from Matrix are sent as a text quoting the message,
// or as a small copy of the photo with the emoji stamped on it.

var _ bridgev2.ReactionHandlingNetworkAPI = (*GVClient)(nil)

// formatGVReactionVerb uses the wording of iMessage Tapbacks where one exists.
func formatGVReactionVerb(emoji string) string {
	bare := strings.ReplaceAll(emoji, "️", "")
	for _, reaction := range gvReactionEmojis {
		if strings.ReplaceAll(reaction.emoji, "️", "") == bare {
			return reaction.text
		}
	}
	return "Reacted " + emoji + " to"
}

// formatGVReactionText quotes a message the way Google Messages does for reactions over SMS, including the
// invisible spaces, so that it shows up as a real reaction there. Elsewhere it reads as: 👍 to “message”
func formatGVReactionText(emoji, target string) string {
	prefix := "\u200a\u200b" + emoji + "\u200b to “\u200a"
	const suffix = "\u200a”\u200a"
	quote := strings.TrimSpace(target)
	if limit := MaxTextLength - len(prefix) - len(suffix); len(quote) > limit {
		cut := limit - len("…")
		for !utf8.RuneStart(quote[cut]) {
			cut--
		}
		quote = quote[:cut] + "…"
	}
	return prefix + quote + suffix
}

func formatGVMediaReactionText(emoji, mimeType string) string {
	noun := "an attachment"
	switch prefix, _, _ := strings.Cut(mimeType, "/"); prefix {
	case "image":
		noun = "an image"
	case "video":
		noun = "a video"
	case "audio":
		noun = "an audio message"
	}
	return formatGVReactionVerb(emoji) + " " + noun
}

func (gc *GVClient) PreHandleMatrixReaction(ctx context.Context, msg *bridgev2.MatrixReaction) (bridgev2.MatrixReactionPreResponse, error) {
	return bridgev2.MatrixReactionPreResponse{
		SenderID:     "",
		Emoji:        msg.Content.RelatesTo.Key,
		MaxReactions: 1,
	}, nil
}

func (gc *GVClient) HandleMatrixReaction(ctx context.Context, msg *bridgev2.MatrixReaction) (*database.Reaction, error) {
	emoji := msg.PreHandleResp.Emoji
	if emojiAssetName(emoji) == "" || strings.IndexFunc(emoji, unicode.IsLetter) >= 0 {
		return nil, wrapReactionError(errors.New("only emoji reactions can be sent as a text"))
	}
	target, err := gc.getReactionTarget(ctx, msg.Portal, msg.TargetMessage)
	if err != nil {
		return nil, err
	}
	req, err := gc.makeReactionMessage(ctx, emoji, msg.TargetMessage.PartID, target)
	if err != nil {
		return nil, err
	}
	// The text is only a stand-in for the reaction, so don't bridge it back as a new message.
	// It's marked before sending, because the echo can arrive before the send request returns.
	if err = gc.markReactionEcho(ctx, req.TransactionID.ID); err != nil {
		return nil, fmt.Errorf("failed to save reaction transaction ID: %w", err)
	}
	resp, err := gc.sendRequest(ctx, msg.Portal, req)
	if err != nil {
		return nil, err
	}
	// Also remember the message ID, in case later fetches of the thread don't include the transaction ID
	if err = gc.Main.Bridge.DB.KV.SetWithError(ctx, gc.reactionEchoIDKey(resp.ThreadItemID), "1"); err != nil {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to save reaction message ID")
	}
	return &database.Reaction{}, nil
}

// HandleMatrixReactionRemove only removes the reaction locally: a sent text can't be taken back,
// and sending another one about removing it would just be noise.
func (gc *GVClient) HandleMatrixReactionRemove(ctx context.Context, msg *bridgev2.MatrixReactionRemove) error {
	return nil
}

func wrapReactionError(err error) error {
	return bridgev2.WrapErrorInStatus(err).
		WithMessage(err.Error()).
		WithIsCertain(true).
		WithSendNotice(true)
}

func (gc *GVClient) getReactionTarget(ctx context.Context, portal *bridgev2.Portal, target *database.Message) (*gvproto.Message, error) {
	threadID := target.Metadata.(*MessageMetadata).ThreadID
	if threadID == "" {
		threadID = string(portal.ID)
	}
	// The pagination token returns messages older than the given timestamp
	token := strconv.FormatInt(target.Timestamp.Add(time.Second).UnixMilli(), 10)
	resp, err := gc.Client.GetThread(ctx, threadID, 20, token)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch the message being reacted to: %w", gc.wrapSendError(ctx, err))
	}
	idx := slices.IndexFunc(resp.GetThread().GetMessages(), func(msg *gvproto.Message) bool {
		return networkid.MessageID(msg.ID) == target.ID
	})
	if idx < 0 {
		return nil, wrapReactionError(errors.New("couldn't find that message on Google Voice"))
	}
	return resp.Thread.Messages[idx], nil
}

func (gc *GVClient) makeReactionMessage(ctx context.Context, emoji string, partID networkid.PartID, target *gvproto.Message) (*gvproto.ReqSendSMS, error) {
	req := newSendRequest()
	text := target.GetText()
	attachments := target.GetMMS().GetAttachments()
	if target.GetMMS() != nil {
		text = target.GetMMS().GetText()
	}
	var attachment *gvproto.Attachment
	index := 0
	if partID != "" {
		index, _ = strconv.Atoi(string(partID))
	}
	if index >= 0 && index < len(attachments) {
		attachment = attachments[index]
	}
	switch {
	case attachment != nil && attachment.MediaType == gvproto.Attachment_PHOTO:
		data, _, err := gc.Client.DownloadAttachment(ctx, attachment.ID, attachment.MediaType)
		if err == nil {
			data, err = stampReaction(data, emoji, emojiAssetDir())
		}
		if err != nil {
			zerolog.Ctx(ctx).Err(err).Msg("Failed to stamp reaction on photo, sending text instead")
			req.Text = formatGVMediaReactionText(emoji, "image/jpeg")
		} else {
			req.Media = &gvproto.ReqSendSMS_Media{Type: gvproto.ReqSendSMS_Media_JPEG, Data: data}
		}
	case attachment != nil && strings.TrimSpace(text) == "":
		req.Text = formatGVMediaReactionText(emoji, attachment.MimeType)
	case strings.TrimSpace(text) != "":
		req.Text = formatGVReactionText(emoji, text)
	default:
		return nil, wrapReactionError(errors.New("reactions can only be sent for texts and attachments"))
	}
	return req, nil
}

const reactionEchoKeyPrefix = "gv_reaction_echo:"

func (gc *GVClient) reactionEchoKey(txnID int64) database.Key {
	return database.Key(reactionEchoKeyPrefix + string(gc.UserLogin.ID) + ":" + strconv.FormatInt(txnID, 10))
}

func (gc *GVClient) reactionEchoIDKey(messageID string) database.Key {
	return database.Key(reactionEchoKeyPrefix + string(gc.UserLogin.ID) + ":id:" + messageID)
}

func (gc *GVClient) markReactionEcho(ctx context.Context, txnID int64) error {
	return gc.Main.Bridge.DB.KV.SetWithError(ctx, gc.reactionEchoKey(txnID), "1")
}

func (gc *GVClient) isReactionEcho(ctx context.Context, msg *gvproto.Message) bool {
	if msg.GetType() != gvproto.Message_SMS_OUT {
		return false
	}
	return msg.TransactionID != 0 && gc.Main.Bridge.DB.KV.Get(ctx, gc.reactionEchoKey(msg.TransactionID)) != "" ||
		gc.Main.Bridge.DB.KV.Get(ctx, gc.reactionEchoIDKey(msg.ID)) != ""
}
