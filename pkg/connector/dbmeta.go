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
	"maunium.net/go/mautrix/bridgev2/database"
)

func (gv *GVConnector) GetDBMetaTypes() database.MetaTypes {
	return database.MetaTypes{
		Portal: func() any {
			return &PortalMetadata{}
		},
		Ghost: func() any {
			return &GhostMetadata{}
		},
		Message: func() any {
			return &MessageMetadata{}
		},
		UserLogin: func() any {
			return &UserLoginMetadata{}
		},
	}
}

type GhostMetadata struct {
	Phone string `json:"phone"`
}

type UserLoginMetadata struct {
	Cookies          map[string]string `json:"cookies"`
	Prefix           string            `json:"prefix"`
	PushDeviceID     string            `json:"push_device_id,omitempty"`
	OAuthCookies     bool              `json:"oauth_cookies,omitempty"`
	NeedsPushRelogin bool              `json:"needs_push_relogin,omitempty"`

	ThreadSyncDone  bool   `json:"thread_sync_done,omitempty"`
	ThreadSyncToken string `json:"thread_sync_token,omitempty"`
	ThreadSyncCount int    `json:"thread_sync_count,omitempty"`
}

func (m *UserLoginMetadata) CopyFrom(other any) {
	updated := other.(*UserLoginMetadata)
	m.Cookies = updated.Cookies
	m.Prefix = updated.Prefix
	m.OAuthCookies = updated.OAuthCookies
	m.NeedsPushRelogin = updated.NeedsPushRelogin
}

type PortalMetadata struct {
	Participants []string `json:"participants"`
}

type MessageMetadata struct {
	// The Google Voice thread the message came from, if it's not the thread of the portal.
	ThreadID string `json:"thread_id,omitempty"`
}
