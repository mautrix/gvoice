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
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.mau.fi/util/random"
)

const maxOAuthResponseBytes = 1 << 20

type OAuthError struct {
	StatusCode int
	ErrorCode  string
	Message    string
}

func (e *OAuthError) Error() string {
	if e.ErrorCode != "" {
		return fmt.Sprintf("google oauth error %s (status %d)", e.ErrorCode, e.StatusCode)
	}
	if e.Message != "" {
		return fmt.Sprintf("google oauth error: %s (status %d)", e.Message, e.StatusCode)
	}
	return fmt.Sprintf("unexpected google oauth status code %d", e.StatusCode)
}

func (e *OAuthError) IsAuthError() bool {
	switch e.ErrorCode {
	case "BadAuthentication",
		"NeedsBrowser",
		"WebLoginRequired",
		"AccountDisabled",
		"AccountDeleted",
		"TermsNotAgreed",
		"InvalidSecondFactor",
		"CaptchaRequired",
		"DeviceManagementRequiredOrSyncDisabled",
		"INVALID_TOKENS":
		return true
	case "ServiceUnavailable", "Unknown", "RETRY":
		return false
	}
	return e.StatusCode == http.StatusUnauthorized || e.StatusCode == http.StatusForbidden
}

var (
	androidAuthHTTP     = newAndroidAuthClient()
	oauthMultiLoginHTTP = &http.Client{Timeout: 30 * time.Second}
)

func newAndroidAuthClient() *http.Client {
	var protocols http.Protocols
	protocols.SetHTTP1(true)
	return &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   30 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			MaxIdleConns:          10,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
			Protocols:             &protocols,
		},
		Timeout: 30 * time.Second,
	}
}

func postAndroidAuth(ctx context.Context, form url.Values) (map[string]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, EndpointAndroidAuth, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("failed to prepare android auth request: %w", err)
	}
	req.Header.Set("Content-Type", ContentTypeFormData)
	req.Header.Set("User-Agent", AndroidAuthUserAgent)
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := androidAuthHTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send android auth request: %w", err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to read android auth response: %w", err)
	}
	kv := make(map[string]string)
	for line := range strings.SplitSeq(string(body), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			kv[k] = v
		}
	}
	if resp.StatusCode >= 400 || kv["Error"] != "" {
		return nil, &OAuthError{StatusCode: resp.StatusCode, ErrorCode: kv["Error"]}
	}
	return kv, nil
}

func ExchangeOAuthToken(ctx context.Context, oauthToken string) (map[string]string, string, error) {
	oauthToken = strings.TrimSpace(oauthToken)
	if oauthToken == "" {
		return nil, "", errors.New("empty oauth token")
	}
	androidID := hex.EncodeToString(random.Bytes(8))
	exchangeKV, err := postAndroidAuth(ctx, url.Values{
		"accountType":                  {"HOSTED_OR_GOOGLE"},
		"has_permission":               {"1"},
		"add_account":                  {"1"},
		"ACCESS_TOKEN":                 {"1"},
		"Token":                        {oauthToken},
		"service":                      {"ac2dm"},
		"source":                       {"android"},
		"androidId":                    {androidID},
		"device_country":               {"us"},
		"operatorCountry":              {"us"},
		"lang":                         {"en"},
		"sdk_version":                  {"34"},
		"google_play_services_version": {"240913000"},
		"client_sig":                   {GooglePlayServicesSig},
		"callerSig":                    {GooglePlayServicesSig},
		"callerPkg":                    {OAuthGMSApp},
		"get_accountid":                {"1"},
		"droidguard_results":           {"dummy123"},
	})
	if err != nil {
		return nil, "", err
	}
	masterToken, email, accountID := exchangeKV["Token"], exchangeKV["Email"], exchangeKV["accountId"]
	if masterToken == "" || email == "" || accountID == "" {
		return nil, "", &OAuthError{StatusCode: http.StatusOK, Message: "incomplete token exchange response"}
	}

	oauthKV, err := postAndroidAuth(ctx, url.Values{
		"accountType":                  {"HOSTED_OR_GOOGLE"},
		"Email":                        {email},
		"has_permission":               {"1"},
		"Token":                        {masterToken},
		"service":                      {OAuthLoginService},
		"source":                       {"android"},
		"androidId":                    {androidID},
		"app":                          {OAuthChromeApp},
		"client_sig":                   {GooglePlayServicesSig},
		"device_country":               {"us"},
		"operatorCountry":              {"us"},
		"lang":                         {"en"},
		"sdk_version":                  {"34"},
		"google_play_services_version": {"240913000"},
	})
	if err != nil {
		return nil, "", err
	}
	authToken := oauthKV["Auth"]
	if authToken == "" {
		return nil, "", &OAuthError{StatusCode: http.StatusOK, Message: "missing oauth login token"}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, EndpointOAuthMultiLogin, nil)
	if err != nil {
		return nil, "", fmt.Errorf("failed to prepare multilogin request: %w", err)
	}
	req.Header.Set("Authorization", fmt.Sprintf("MultiBearer %s:%s", authToken, accountID))
	req.Header.Set("Content-Type", ContentTypeFormData)
	req.Header.Set("User-Agent", UserAgent)
	resp, err := oauthMultiLoginHTTP.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("failed to send multilogin request: %w", err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthResponseBytes))
	if err != nil {
		return nil, "", fmt.Errorf("failed to read multilogin response: %w", err)
	}
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(body), []byte(")]}'")))
	var omlResp struct {
		Status  string `json:"status"`
		Cookies []struct {
			Name   string  `json:"name"`
			Value  string  `json:"value"`
			Domain string  `json:"domain"`
			MaxAge float64 `json:"maxAge"`
		} `json:"cookies"`
	}
	jsonErr := json.Unmarshal(trimmed, &omlResp)
	if resp.StatusCode >= 400 || (jsonErr == nil && omlResp.Status != "OK") {
		return nil, "", &OAuthError{StatusCode: resp.StatusCode, ErrorCode: omlResp.Status}
	}
	if jsonErr != nil {
		return nil, "", &OAuthError{StatusCode: resp.StatusCode, Message: fmt.Sprintf("failed to parse multilogin response: %v", jsonErr)}
	}
	cookies := make(map[string]string, len(omlResp.Cookies))
	for _, c := range omlResp.Cookies {
		if c.Domain == ".google.com" && c.Name != "" && c.Value != "" && c.MaxAge >= 0 {
			cookies[c.Name] = c.Value
		}
	}
	for _, name := range RequiredCookies {
		if cookies[name] == "" {
			return nil, "", &OAuthError{StatusCode: resp.StatusCode, Message: fmt.Sprintf("multilogin response missing required cookie %s", name)}
		}
	}
	return cookies, email, nil
}
