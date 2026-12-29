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
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/util/exhttp"
	"go.mau.fi/util/pblite"
	"go.mau.fi/util/shape"
	"google.golang.org/protobuf/proto"

	"go.mau.fi/mautrix-gvoice/pkg/libgv/gvproto"
	"go.mau.fi/mautrix-gvoice/pkg/libgv/utf16chunk"
)

func SAPISIDHash(origin, sapisid string) string {
	// Copied from libgm - TODO: move to shared library
	ts := time.Now().Unix()
	hash := sha1.Sum([]byte(fmt.Sprintf("%d %s %s", ts, sapisid, origin)))
	return fmt.Sprintf("SAPISIDHASH %d_%x", ts, hash[:])
}

func (c *Client) prepareHeaders(req *http.Request) {
	req.Header.Set("Sec-Ch-Ua", CHUserAgent)
	req.Header.Set("Sec-Ch-Ua-Platform", CHPlatform)
	req.Header.Set("Sec-Ch-Ua-Mobile", "?0")
	req.Header.Set("User-Agent", UserAgent)
	if req.URL.Host != AccountsDomain {
		req.Header.Set("X-Goog-AuthUser", c.AuthUser)
	}
	if req.URL.Host == APIDomain {
		req.Header.Set("X-Client-Version", ClientVersion)
		req.Header.Set("X-ClientDetails", ClientDetails)
		req.Header.Set("X-JavaScript-User-Agent", JavaScriptUserAgent)
		req.Header.Set("X-Requested-With", "XMLHttpRequest")
		req.Header.Set("X-Goog-Encode-Response-If-Executable", "base64")
	}
	if req.URL.Host == ContactsDomain {
		req.Header.Set("X-Goog-Api-Key", APIKey)
		req.Header.Set("X-Goog-Encode-Response-If-Executable", "base64")
	}
	if req.URL.Host == WaaDomain {
		req.Header.Set("X-Goog-Api-Key", WaaAPIKey)
		req.Header.Set("X-User-Agent", WaaXUserAgent)
	}
	req.Header.Set("Sec-Fetch-Dest", "empty")
	if req.URL.Host == AccountsDomain {
		req.Header.Set("Sec-Fetch-Mode", "same-origin")
	} else {
		req.Header.Set("Sec-Fetch-Mode", "cors")
	}
	if strings.HasSuffix(req.URL.Host, "."+APIDomain) {
		req.Header.Set("Sec-Fetch-Site", "same-site")
	} else {
		req.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Accept-Language", "en-US,en;q=0.5")
	if req.URL.Host == UploadDomain {
		req.Header.Set("Origin", "https://"+UploadDomain)
		req.Header.Set("Referer", "https://"+UploadDomain+"/")
	} else if req.URL.Host == AccountsDomain {
		req.Header.Set("Origin", "https://"+AccountsDomain)
		req.Header.Set("Referer", RotateCookiesReferer)
	} else {
		req.Header.Set("Origin", Origin)
		req.Header.Set("Referer", Origin+"/")
	}
	c.cookiesLock.RLock()
	defer c.cookiesLock.RUnlock()
	for name, value := range c.cookies {
		if name == "OSID" && req.URL.Host != VoiceDomain {
			continue
		}
		req.AddCookie(&http.Cookie{
			Name:  name,
			Value: value,
		})
		if name == "SAPISID" && req.URL.Host != AccountsDomain {
			req.Header.Set("Authorization", SAPISIDHash(Origin, value))
		}
	}
}

var (
	errMissingContentType = errors.New("missing Content-Type header")
	errInvalidBodyType    = errors.New("invalid body type")
	errGetWithBody        = errors.New("GET requests can't have a body")
)

type ResponseError struct {
	Req            *http.Request
	Resp           *http.Response
	Body           []byte
	VoiceError     *gvproto.VoiceError
	VoiceErrorCode string
}

func (re *ResponseError) Error() string {
	if re.VoiceError.GetCode() != gvproto.VoiceError_UNKNOWN_CODE {
		return fmt.Sprintf("unexpected status code %d (voice error %s)", re.Resp.StatusCode, re.VoiceError.GetCode())
	}
	if re.VoiceErrorCode != "" {
		return fmt.Sprintf("unexpected status code %d (voice error %s)", re.Resp.StatusCode, re.VoiceErrorCode)
	}
	return fmt.Sprintf("unexpected status code %d", re.Resp.StatusCode)
}

func validVoiceErrorCode(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' && c != '.' && c != '-' {
			return false
		}
	}
	return true
}

func decodeBase64Field(s string) ([]byte, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, false
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if raw, err := enc.DecodeString(s); err == nil {
			return raw, len(raw) > 0
		}
	}
	return nil, false
}

func parseVoiceError(body []byte) (*gvproto.VoiceError, string, []byte) {
	jsonData, ok := bytes.CutPrefix(body, []byte("voice_error: "))
	if !ok {
		return nil, "", nil
	}
	var wrapper struct {
		ErrorCode    json.RawMessage `json:"error_code"`
		Base64Format json.RawMessage `json:"base64_format"`
	}
	if json.Unmarshal(jsonData, &wrapper) != nil {
		return nil, "", nil
	}
	var errCode string
	if len(wrapper.ErrorCode) > 0 {
		var s string
		if json.Unmarshal(wrapper.ErrorCode, &s) == nil && validVoiceErrorCode(s) {
			errCode = s
		}
	}
	var b64 string
	if len(wrapper.Base64Format) == 0 || json.Unmarshal(wrapper.Base64Format, &b64) != nil {
		return nil, errCode, nil
	}
	rawProto, ok := decodeBase64Field(b64)
	if !ok {
		return nil, errCode, nil
	}
	var voiceErr gvproto.VoiceError
	if proto.Unmarshal(rawProto, &voiceErr) != nil {
		return nil, errCode, rawProto
	}
	return &voiceErr, errCode, rawProto
}

func (re *ResponseError) IsAuthError() bool {
	return re.Resp.StatusCode == http.StatusUnauthorized || re.Resp.StatusCode == http.StatusForbidden
}

func IsNotFoundError(err error) bool {
	var re *ResponseError
	return errors.As(err, &re) && re.Resp.StatusCode == http.StatusNotFound
}

func IsAuthError(err error) bool {
	var re *ResponseError
	if errors.As(err, &re) {
		return re.IsAuthError()
	}
	var oe *OAuthError
	if errors.As(err, &oe) {
		return oe.IsAuthError()
	}
	return false
}

const MaxRetryCount = 2

func (c *Client) MakeRequest(ctx context.Context, method, baseAddr string, query url.Values, headers http.Header, body any) (*http.Response, error) {
	parsedAddr, err := url.Parse(baseAddr)
	if err != nil {
		return nil, fmt.Errorf("failed to parse URL: %w", err)
	}
	if strings.HasSuffix(parsedAddr.Host, APIDomain) && parsedAddr.Host != WaaDomain {
		if query == nil {
			query = make(url.Values)
		}
		query.Set("key", APIKey)
		if parsedAddr.Host == APIDomain || parsedAddr.Host == ContactsDomain {
			query.Set("alt", "proto")
		}
	}
	if query != nil {
		parsedAddr.RawQuery = query.Encode()
	}
	if headers == nil {
		headers = make(http.Header)
	}

	var realBody io.Reader
	switch typedBody := body.(type) {
	case proto.Message:
		var bodyBytes []byte
		if headers.Get("Content-Type") == ContentTypeProtobuf {
			bodyBytes, err = proto.Marshal(typedBody)
		} else {
			bodyBytes, err = pblite.Marshal(typedBody)
			headers.Set("Content-Type", ContentTypePBLite)
		}
		if err != nil {
			return nil, fmt.Errorf("failed to marshal body: %w", err)
		}
		realBody = bytes.NewReader(bodyBytes)
	case url.Values:
		realBody = strings.NewReader(typedBody.Encode())
		headers.Set("Content-Type", ContentTypeFormData)
	case io.Reader:
		realBody = typedBody
	case string:
		realBody = strings.NewReader(typedBody)
	case []byte:
		realBody = bytes.NewReader(typedBody)
	case nil:
		// no request body
	default:
		return nil, fmt.Errorf("%w %T", errInvalidBodyType, body)
	}
	if realBody != nil {
		if headers.Get("Content-Type") == "" {
			return nil, errMissingContentType
		}
		if method == http.MethodGet {
			return nil, errGetWithBody
		}
	}

	retryCount := 0
	for {
		req, resp, err := c.makeRequestDirect(ctx, method, parsedAddr, headers.Clone(), realBody, retryCount > 0)
		if err != nil || resp.StatusCode >= 400 {
			if (err != nil && !exhttp.IsNetworkError(err)) ||
				(resp != nil && resp.StatusCode < 500) ||
				retryCount >= MaxRetryCount {
				return nil, c.logRequestFail(ctx, parsedAddr, req, resp, err, retryCount, 0)
			}
			retryCount++
			retryIn := time.Duration(retryCount) * 2 * time.Second
			_ = c.logRequestFail(ctx, parsedAddr, req, resp, err, retryCount, retryIn)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(retryIn):
				continue
			}
		}
		logLevel := zerolog.DebugLevel
		if baseAddr == EndpointRealtimeChannel && method == http.MethodGet {
			logLevel = zerolog.TraceLevel
		}
		zerolog.Ctx(ctx).WithLevel(logLevel).
			Int("status_code", resp.StatusCode).
			Stringer("request_url", parsedAddr).
			Int("retry_count", retryCount).
			Msg("Request successful")
		return resp, nil
	}
}

func (c *Client) makeRequestDirect(ctx context.Context, method string, parsedAddr *url.URL, headers http.Header, body io.Reader, isRetry bool) (*http.Request, *http.Response, error) {
	if isRetry && body != nil {
		bodySeeker, ok := body.(io.Seeker)
		if ok {
			_, err := bodySeeker.Seek(0, io.SeekStart)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to seek body: %w", err)
			}
		} else {
			return nil, nil, fmt.Errorf("can't retry request with non-seekable body")
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, parsedAddr.String(), body)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to prepare request: %w", err)
	}
	req.Header = headers.Clone()
	c.prepareHeaders(req)
	httpClient := c.HTTP
	if method == http.MethodGet && parsedAddr.Host == RealtimeDomain {
		httpClient = c.lpHTTP
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return req, nil, fmt.Errorf("failed to send request: %w", err)
	}
	if strings.HasSuffix(parsedAddr.Host, APIDomain) || parsedAddr.Host == AccountsDomain {
		c.updateCookies(ctx, resp)
	}
	return req, resp, nil
}

func (c *Client) logRequestFail(ctx context.Context, addr *url.URL, req *http.Request, resp *http.Response, err error, retryCount int, retryIn time.Duration) error {
	logEvt := zerolog.Ctx(ctx).Warn().
		Stringer("request_url", addr).
		Int("retry_count", retryCount)
	var data []byte
	var voiceErr *gvproto.VoiceError
	var voiceErrCode string
	if resp != nil {
		data, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		var rawVoiceErr []byte
		voiceErr, voiceErrCode, rawVoiceErr = parseVoiceError(data)
		logEvt.
			Int("status_code", resp.StatusCode)
		if voiceErrCode != "" {
			logEvt.Str("voice_error_code", voiceErrCode)
		}
		if voiceErr.GetCode() != gvproto.VoiceError_UNKNOWN_CODE {
			logEvt.Stringer("voice_error", voiceErr.GetCode())
		} else if len(rawVoiceErr) > 0 {
			logEvt.Str("voice_error_shape", shape.Protowire(rawVoiceErr))
		}
		if voiceErr == nil && voiceErrCode == "" {
			if jsonData, ok := bytes.CutPrefix(data, []byte("voice_error: ")); ok {
				if jsonShape := shape.JSON(jsonData, 2); len(jsonShape) > 0 {
					logEvt.Strs("voice_error_json_shape", jsonShape)
				}
			}
		}
		if zerolog.Ctx(ctx).GetLevel() == zerolog.TraceLevel {
			if json.Valid(data) {
				logEvt.RawJSON("response_json", data)
			} else if len(data) < 4096 {
				logEvt.Bytes("response_data", data)
			} else {
				logEvt.Str("response_data", "response too long to log")
			}
		}
	} else {
		logEvt.Err(err)
	}
	if retryIn > 0 {
		logEvt.Stringer("retry_in", retryIn).Msg("Request failed, retrying")
	} else {
		logEvt.Msg("Request failed, not retrying")
	}
	if err != nil {
		return err
	}
	return &ResponseError{
		Req:            req,
		Resp:           resp,
		Body:           data,
		VoiceError:     voiceErr,
		VoiceErrorCode: voiceErrCode,
	}
}

func ReadProtoResponse[T proto.Message](resp *http.Response, err error) (T, error) {
	var out T
	if err != nil {
		return out, err
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	plainMime, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	safetyMime, _, _ := mime.ParseMediaType(resp.Header.Get("X-Goog-Safety-Content-Type"))
	realMime := plainMime
	if safetyMime != "" {
		realMime = safetyMime
	}
	var data []byte
	if realMime == ContentTypePlainText {
		data, err = utf16chunk.NewReader(resp.Body).ReadChunk()
		if err != nil {
			return out, fmt.Errorf("failed to read response chunk: %w", err)
		}
	} else {
		data, err = io.ReadAll(resp.Body)
		if err != nil {
			return out, fmt.Errorf("failed to read response: %w", err)
		}
	}

	out = out.ProtoReflect().New().Interface().(T)
	switch realMime {
	case ContentTypeProtobuf:
		if plainMime == ContentTypePlainText {
			var n int
			n, err = base64.StdEncoding.Decode(data, data)
			if err != nil {
				return out, fmt.Errorf("failed to decode base64: %w", err)
			}
			data = data[:n]
		}
		err = proto.Unmarshal(data, out)
	case ContentTypePBLite, ContentTypePlainText:
		err = pblite.Unmarshal(data, out)
	default:
		return out, fmt.Errorf("unknown response content type %q", realMime)
	}
	if err != nil {
		return out, fmt.Errorf("failed to unmarshal response: %w", err)
	}
	return out, nil
}

func ReadJSONResponse[T any](resp *http.Response, err error) (T, error) {
	var out T
	if err != nil {
		return out, err
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	err = json.NewDecoder(resp.Body).Decode(&out)
	if err != nil {
		return out, fmt.Errorf("failed to unmarshal response: %w", err)
	}
	return out, nil
}
