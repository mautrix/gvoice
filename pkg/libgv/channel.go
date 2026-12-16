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

package libgv

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/util/pblite"

	"go.mau.fi/mautrix-gvoice/pkg/libgv/gvproto"
	"go.mau.fi/mautrix-gvoice/pkg/libgv/utf16chunk"
)

const reqChooseServer = `[[null,null,null,[7,5],null,[null,[null,1],[[["3"]]]]]]`

func watchRequest(id, watchType, since string) string {
	return fmt.Sprintf(`[[["%s",[%s,null,null,[7,5],null,[null,[null,1],[[["%s"]]]],null,1,2],null,3]]]`, id, since, watchType)
}

func (c *Client) SubscribeRealtimeChannel(ctx context.Context, sinceMicros uint64) (string, *gvproto.WebChannelSession, error) {
	since := "null"
	if sinceMicros != 0 {
		since = strconv.FormatUint(sinceMicros, 10)
	}
	chooseServerResp, err := ReadProtoResponse[*gvproto.RespChooseServer](
		c.MakeRequest(ctx, http.MethodPost, EndpointRealtimeChooseServer, nil, http.Header{
			"Content-Type": {ContentTypePBLite},
		}, reqChooseServer),
	)
	if err != nil {
		return "", nil, fmt.Errorf("failed to choose server: %w", err)
	}
	query := url.Values{
		"VER":        {"8"},
		"gsessionid": {chooseServerResp.GSessionID},
		"RID":        {strconv.Itoa(rand.IntN(100000))}, // TODO is this correct?
		"CVER":       {"22"},
		"t":          {"1"},
		//"zx":         {"???"},
	}
	extraHeaders := http.Header{
		"X-WebChannel-Content-Type": {ContentTypePBLite},
	}
	body := url.Values{
		"count":         {"7"},
		"ofs":           {"0"},
		"req0___data__": {watchRequest("1", "2", since)},
		"req1___data__": {watchRequest("2", "3", since)},
		"req2___data__": {watchRequest("3", "3", since)},
		"req3___data__": {watchRequest("4", "1", since)},
		"req4___data__": {watchRequest("5", "1", since)},
		"req5___data__": {watchRequest("6", "1", since)},
		"req6___data__": {watchRequest("9", "1", since)},
	}
	createChannelResp, err := ReadProtoResponse[*gvproto.RespCreateChannel](
		c.MakeRequest(ctx, http.MethodPost, EndpointRealtimeChannel, query, extraHeaders, body),
	)
	if err != nil {
		return "", nil, fmt.Errorf("failed to create channel: %w", err)
	}
	session := createChannelResp.GetData().GetSession()
	if session.GetSessionID() == "" {
		return "", nil, errors.New("create channel response didn't contain a session ID")
	}
	return chooseServerResp.GSessionID, session, nil
}

var ErrTooManyUnknownSID = errors.New("too many repeated unknown SID errors")

var noopSuffix = []byte(`,["noop"]]`)

const ForceResubscribeInterval = 1 * time.Hour

func (c *Client) RunRealtimeChannel(ctx context.Context) error {
	gSessionID, channel, err := c.SubscribeRealtimeChannel(ctx, 0)
	if err != nil {
		return err
	}
	lastResubscribe := time.Now()
	log := zerolog.Ctx(ctx)
	var ackID, lastHeartbeat uint64
	failedRequests := 0
	connected := false
	for {
		if time.Since(lastResubscribe) > ForceResubscribeInterval {
			log.Debug().Msg("Forcing re-subscribe as channel has been alive for too long")
			gSessionID, channel, err = c.SubscribeRealtimeChannel(ctx, lastHeartbeat)
			if err != nil {
				return fmt.Errorf("failed to re-subscribe after timeout: %w", err)
			}
			lastResubscribe = time.Now()
			ackID = 0
			connected = lastHeartbeat != 0
		}
		query := url.Values{
			"VER":        {"8"},
			"gsessionid": {gSessionID},
			"RID":        {"rpc"},
			"SID":        {channel.SessionID},
			"AID":        {strconv.FormatUint(ackID, 10)},
			"CI":         {"0"},
			"TYPE":       {"xmlhttp"},
			"t":          {"1"},
			//"zx":         {"???"},
		}
		log.Trace().
			Uint64("ack_id", ackID).
			Str("session_id", channel.SessionID).
			Str("gsessionid", gSessionID).
			Msg("Making new realtime long polling request")
		resp, err := c.MakeRequest(ctx, http.MethodGet, EndpointRealtimeChannel, query, nil, nil)
		if err != nil {
			var httpErr *ResponseError
			if errors.As(err, &httpErr) && bytes.Contains(httpErr.Body, []byte("Unknown SID")) {
				failedRequests++
				if failedRequests > 10 {
					return ErrTooManyUnknownSID
				}
				sleep := time.Duration(failedRequests-1) * 2 * time.Second
				log.Debug().Stringer("sleep_duration", sleep).Msg("Unknown SID error, re-subscribing")
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(sleep):
				}
				gSessionID, channel, err = c.SubscribeRealtimeChannel(ctx, lastHeartbeat)
				if err != nil {
					return fmt.Errorf("failed to re-subscribe after unknown SID: %w", err)
				}
				lastResubscribe = time.Now()
				ackID = 0
				continue
			}
			return fmt.Errorf("failed to send channel request: %w", err)
		}
		if failedRequests != 0 || !connected {
			log.Debug().
				Int("failure_count", failedRequests).
				Uint64("ack_id", ackID).
				Msg("Realtime long polling connected, sending event")
			c.dispatchEvent(ctx, &RealtimeConnected{})
			connected = true
		}
		reader := utf16chunk.NewReader(resp.Body)
	ReadLoop:
		for {
			var chunk []byte
			chunk, err = reader.ReadChunk()
			if err != nil {
				_ = resp.Body.Close()
				if errors.Is(err, io.EOF) {
					break
				} else if errors.Is(err, context.Canceled) {
					return ctx.Err()
				}
				var netErr net.Error
				if errors.As(err, &netErr) && netErr.Timeout() {
					log.Debug().Err(err).Msg("Realtime long polling request timed out")
					break
				}
				log.Err(err).Msg("Failed to read chunk")
				break
			}
			var entries []json.RawMessage
			err = json.Unmarshal(chunk, &entries)
			if err != nil {
				_ = resp.Body.Close()
				log.Err(err).Msg("Failed to parse chunk into list")
				break
			}
			reconnect := false
			for i, entry := range entries {
				if bytes.HasSuffix(entry, noopSuffix) {
					var parsed gvproto.WebChannelNoopEvent
					err = pblite.Unmarshal(entry, &parsed)
					if err != nil {
						log.Debug().RawJSON("failed_entry", entry).Msg("Failed to parse noop channel entry")
						return fmt.Errorf("failed to parse entry #%d: %w", i+1, err)
					}
					ackID = parsed.ArrayID
				} else {
					var parsed gvproto.WebChannelEvent
					err = pblite.Unmarshal(entry, &parsed)
					if err != nil {
						log.Debug().RawJSON("failed_entry", entry).Msg("Failed to parse channel entry")
						return fmt.Errorf("failed to parse entry #%d: %w", i+1, err)
					}
					if len(parsed.GetDataWrapper()) == 1 && parsed.GetDataWrapper()[0].GetAltData().GetReconnect() {
						reconnect = true
						continue
					}
					for _, wrapper := range parsed.GetDataWrapper() {
						for _, data := range wrapper.GetData() {
							if ts, err := strconv.ParseUint(data.GetEvent().GetSub3().GetUnknownTimestamp(), 10, 64); err == nil {
								lastHeartbeat = ts
							}
						}
					}
					ackID = parsed.ArrayID
					c.dispatchEvent(ctx, &RealtimeEvent{WebChannelEvent: &parsed})
				}
				failedRequests = 0
			}
			if reconnect {
				_ = resp.Body.Close()
				log.Debug().Msg("Got event that probably means we need to reconnect")
				gSessionID, channel, err = c.SubscribeRealtimeChannel(ctx, lastHeartbeat)
				if err != nil {
					return fmt.Errorf("failed to re-subscribe after timeout: %w", err)
				}
				lastResubscribe = time.Now()
				ackID = 0
				connected = lastHeartbeat != 0
				break ReadLoop
			}
		}
	}
}
