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
	"net/url"
	"strings"
)

const UserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/157.0.0.0 Safari/537.36"
const CHUserAgent = `"Not-A.Brand";v="99", "Google Chrome";v="157", "Chromium";v="157"`
const CHPlatform = `"Linux"`
const ClientVersion = "1024675141"
const JavaScriptUserAgent = "google-api-javascript-client/1.1.0"
const WaaXUserAgent = "grpc-web-javascript/0.1"

var ClientDetails = url.Values{
	"appVersion": {strings.TrimPrefix(UserAgent, "Mozilla/")},
	"platform":   {"Linux x86_64"},
	"userAgent":  {UserAgent},
}.Encode()

const (
	ContentTypeProtobuf  = "application/x-protobuf"
	ContentTypePBLite    = "application/json+protobuf"
	ContentTypeFormData  = "application/x-www-form-urlencoded"
	ContentTypePlainText = "text/plain"
	ContentTypeJSON      = "application/json"
)

const (
	APIKey        = "AIzaSyDTYc1N4xiODyrQYK0Kl6g_y279LjYkrBg"
	UploadOPI     = "111538494"
	WaaAPIKey     = "AIzaSyBGb5fGAyC-pRcRU6MUHb__b_vKha71HRE"
	WaaRequestKey = "/JR8jsAkqotcKsEKhXic"
)

var RequiredCookies = []string{"SID", "HSID", "SSID", "APISID", "SAPISID"}

const (
	AndroidAuthUserAgent  = "GoogleAuth/1.4"
	GooglePlayServicesSig = "38918a453d07199354f8b19af05ec6562ced5788"
	OAuthLoginService     = "oauth2:https://www.google.com/accounts/OAuthLogin"
	OAuthChromeApp        = "com.android.chrome"
	OAuthGMSApp           = "com.google.android.gms"
)

const (
	VoiceDomain = "voice.google.com"
	Origin      = "https://" + VoiceDomain

	APIDomain         = "clients6.google.com"
	RealtimeDomain    = "signaler-pa." + APIDomain
	ContactsDomain    = "peoplestack-pa." + APIDomain
	UploadDomain      = "docs.google.com"
	WaaDomain         = "waa-pa." + APIDomain
	AccountsDomain    = "accounts.google.com"
	AndroidAuthDomain = "android.clients.google.com"

	APIBaseURL                    = "https://" + APIDomain + "/voice/v1/voiceclient"
	EndpointGetAccount            = APIBaseURL + "/account/get"
	EndpointGetThread             = APIBaseURL + "/api2thread/get"
	EndpointListThreads           = APIBaseURL + "/api2thread/list"
	EndpointGetSIPRegisterInfo    = APIBaseURL + "/sipregisterinfo/get"
	EndpointGetThreadingInfo      = APIBaseURL + "/threadinginfo/get"
	EndpointSendSMS               = APIBaseURL + "/api2thread/sendsms"
	EndpointUpdateAttributes      = APIBaseURL + "/thread/updateattributes"
	EndpointBatchUpdateAttributes = APIBaseURL + "/thread/batchupdateattributes"
	EndpointMarkAllRead           = APIBaseURL + "/thread/markallread"
	EndpointDeleteThread          = APIBaseURL + "/thread/delete"
	EndpointDeleteMessages        = APIBaseURL + "/threaditem/batchdelete"

	RealtimeBaseURL              = "https://" + RealtimeDomain
	EndpointRealtimeChannel      = RealtimeBaseURL + "/punctual/multi-watch/channel"
	EndpointRealtimeChooseServer = RealtimeBaseURL + "/punctual/v1/chooseServer"

	EndpointUpload                    = "https://" + UploadDomain + "/upload/photos/resumable"
	EndpointDownloadTemplate          = "https://voice.google.com/u/%s/a/i/%s"
	EndpointDownloadVideoTemplate     = "https://voice.google.com/u/%s/a/vi/%s"
	EndpointDownloadAudioTemplate     = "https://voice.google.com/u/%s/a/au/%s"
	EndpointDownloadVoicemailTemplate = "https://voice.google.com/u/%s/a/v/%s"
	EndpointDownloadVCardTemplate     = "https://voice.google.com/u/%s/a/vc/%s"
	DownloadURLPrefix                 = "https://voice.usercontent.google.com/"

	ContactsBaseURL              = "https://" + ContactsDomain + "/$rpc/peoplestack.PeopleStackAutocompleteService"
	EndpointAutocompleteContacts = ContactsBaseURL + "/Autocomplete"
	EndpointLookupContacts       = ContactsBaseURL + "/Lookup"

	WaaBaseURL        = "https://" + WaaDomain + "/$rpc/google.internal.waa.v1.Waa"
	EndpointCreateWaa = WaaBaseURL + "/Create"
	EndpointPingWaa   = WaaBaseURL + "/Ping"

	EndpointEmbeddedSetup   = "https://" + AccountsDomain + "/EmbeddedSetup"
	EndpointAndroidAuth     = "https://" + AndroidAuthDomain + "/auth"
	EndpointOAuthMultiLogin = "https://" + AccountsDomain + "/oauth/multilogin?source=ChromiumBrowser&reuse=0"
	EndpointRotateCookies   = "https://" + AccountsDomain + "/RotateCookies"
	RotateCookiesReferer    = "https://" + AccountsDomain + "/RotateCookiesPage?og_pid=72&rot=3&origin=https%3A%2F%2Fvoice.google.com&exp_id=0"
)
