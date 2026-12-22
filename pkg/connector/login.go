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
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/rs/zerolog"
	"go.mau.fi/util/l10n"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/status"

	"go.mau.fi/mautrix-gvoice/pkg/libgv"
	"go.mau.fi/mautrix-gvoice/pkg/libgv/gvproto"
)

const (
	LoginFlowIDCookies = "cookies"

	LoginStepIDCookies  = "fi.mau.gvoice.cookies"
	LoginStepIDComplete = "fi.mau.gvoice.complete"
)

var ErrLoginNoVoiceNumber = bridgev2.RespError{
	ErrCode:        "FI.MAU.GVOICE.NO_NUMBER",
	Err:            "This Google account doesn't have a Google Voice number. Finish setting up Google Voice at voice.google.com, or sign in with the Google account that has your number, then try again.",
	StatusCode:     http.StatusBadRequest,
	LoginErrorKind: mautrix.LoginErrorKindUserAccount,
}

var ErrLoginAccountNotFound = bridgev2.RespError{
	ErrCode:        "FI.MAU.GVOICE.ACCOUNT_NOT_FOUND",
	Err:            "Google Voice didn't find an account for this sign-in. Make sure you're signed in to voice.google.com with the Google account that has your Google Voice number, then try again.",
	StatusCode:     http.StatusBadRequest,
	LoginErrorKind: mautrix.LoginErrorKindUserAccount,
}

var loginFlows = []bridgev2.LoginFlow{{
	Name:        msgFlowCookiesName.Message(),
	Description: msgFlowCookiesDescription.Message(),
	ID:          LoginFlowIDCookies,
}}

func (gv *GVConnector) GetLoginFlows() []bridgev2.LoginFlow {
	return loginFlows
}

func (gv *GVConnector) CreateLogin(ctx context.Context, user *bridgev2.User, flowID string) (bridgev2.LoginProcess, error) {
	if flowID != LoginFlowIDCookies {
		return nil, bridgev2.ErrInvalidLoginFlowID
	}
	return &GVLogin{User: user, Main: gv}, nil
}

type GVLogin struct {
	User *bridgev2.User
	Main *GVConnector
}

var _ bridgev2.LoginProcessCookies = (*GVLogin)(nil)

var cookieLoginStep = &bridgev2.LoginStep{
	Type:         bridgev2.LoginStepTypeCookies,
	StepID:       LoginStepIDCookies,
	Instructions: msgStepCookiesInstructions.Message(),
	CookiesParams: &bridgev2.LoginCookiesParams{
		URL:               "https://voice.google.com/signup",
		WaitForURLPattern: "^https://voice\\.google\\.com/u/\\d+(?:[/?#].*)?$",
		Fields:            []bridgev2.LoginCookieField{},
	},
}

var requiredCookies = []string{"SID", "HSID", "SSID", "APISID", "SAPISID"}

func init() {
	cookies := map[string]string{
		"OSID":             "voice.google.com",
		"COMPASS":          "clients6.google.com",
		"SID":              ".google.com",
		"HSID":             ".google.com",
		"SSID":             ".google.com",
		"APISID":           ".google.com",
		"SAPISID":          ".google.com",
		"__Secure-1PSIDTS": ".google.com",
	}
	cookieLoginStep.CookiesParams.Fields = make([]bridgev2.LoginCookieField, len(cookies))
	i := 0
	for cookie, domain := range cookies {
		cookieLoginStep.CookiesParams.Fields[i] = bridgev2.LoginCookieField{
			ID:       cookie,
			Required: slices.Contains(requiredCookies, cookie),
			Sources: []bridgev2.LoginCookieFieldSource{{
				Type:         bridgev2.LoginCookieTypeCookie,
				Name:         cookie,
				CookieDomain: domain,
			}},
		}
		i++
	}
}

func (gl *GVLogin) Start(ctx context.Context) (*bridgev2.LoginStep, error) {
	return cookieLoginStep, nil
}

func (gl *GVLogin) Cancel() {}

func accountHasVoiceNumber(ctx context.Context, acc *gvproto.RespGetAccount) bool {
	if acc.GetAccount().GetPrimaryDestinationID() != "" {
		return true
	}
	voicePhones := 0
	for _, phone := range acc.GetAccount().GetPhones() {
		if phone.GetAccountPhone().GetBranding() == gvproto.AccountPhone_GOOGLE_VOICE {
			voicePhones++
		}
	}
	zerolog.Ctx(ctx).Warn().
		Int("phone_count", len(acc.GetAccount().GetPhones())).
		Int("voice_phone_count", voicePhones).
		Msg("Google Voice account has no primary number")
	return voicePhones > 0
}

func (gl *GVLogin) SubmitCookies(ctx context.Context, cookies map[string]string) (*bridgev2.LoginStep, error) {
	cli := libgv.NewClient(cookies)
	acc, err := cli.GetAccount(ctx)
	if err != nil {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to get account")
		if libgv.IsNotFoundError(err) {
			return nil, fmt.Errorf("%w: %w", ErrLoginAccountNotFound, err)
		}
		return nil, wrapRespError(err)
	}
	if !accountHasVoiceNumber(ctx, acc) {
		return nil, ErrLoginNoVoiceNumber
	}
	// TODO is google account email available somehow?
	loginID := networkid.UserLoginID(fmt.Sprintf("%s|%s", gl.User.MXID, acc.Account.PrimaryDestinationID))
	prefix, err := gl.Main.DB.GetLoginPrefix(ctx, loginID)
	if err != nil {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to get login prefix")
		return nil, err
	}
	ul, err := gl.User.NewLogin(ctx, &database.UserLogin{
		ID:         loginID,
		RemoteName: acc.Account.PrimaryDestinationID,
		RemoteProfile: status.RemoteProfile{
			Phone: acc.Account.PrimaryDestinationID,
		},
		Metadata: &UserLoginMetadata{
			Cookies: cli.GetCookies(),
			Prefix:  prefix,
		},
	}, &bridgev2.NewLoginParams{
		DeleteOnConflict: false,
	})
	if err != nil {
		return nil, err
	}
	go ul.Client.(*GVClient).connectRealtime()
	return &bridgev2.LoginStep{
		Type:         bridgev2.LoginStepTypeComplete,
		StepID:       LoginStepIDComplete,
		Instructions: msgStepCompleteInstructions.Render(l10n.Params{"number": acc.Account.PrimaryDestinationID}),
		CompleteParams: &bridgev2.LoginCompleteParams{
			UserLoginID: ul.ID,
			UserLogin:   ul,
		},
	}, nil
}
