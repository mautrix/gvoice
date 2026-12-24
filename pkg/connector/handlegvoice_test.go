package connector

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
	"go.mau.fi/util/dbutil"
	_ "go.mau.fi/util/dbutil/litestream"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/id"
)

type stubMatrix struct {
	bridgev2.MatrixConnector
}

func (stubMatrix) Init(*bridgev2.Bridge)         {}
func (stubMatrix) BotIntent() bridgev2.MatrixAPI { return nil }

func newTestClient(t *testing.T) *GVClient {
	ctx := t.Context()
	rawDB, err := dbutil.NewWithDialect(filepath.Join(t.TempDir(), "test.db"), "sqlite3-fk-wal")
	require.NoError(t, err)
	t.Cleanup(func() { _ = rawDB.Close() })
	br := bridgev2.NewBridge("gvoice", rawDB, zerolog.Nop(), nil, stubMatrix{}, &GVConnector{}, func(*bridgev2.Bridge) bridgev2.CommandProcessor { return nil })
	br.BackgroundCtx = ctx
	require.NoError(t, br.DB.Upgrade(ctx))
	return &GVClient{
		Main:       br.Network.(*GVConnector),
		UserLogin:  &bridgev2.UserLogin{UserLogin: &database.UserLogin{ID: "login"}},
		lastEvents: make(map[string]time.Time),
	}
}

func insertPortal(t *testing.T, gc *GVClient, key networkid.PortalKey, mxid id.RoomID) {
	require.NoError(t, gc.Main.Bridge.DB.Portal.Insert(t.Context(), &database.Portal{
		BridgeID:  gc.Main.Bridge.ID,
		PortalKey: key,
		MXID:      mxid,
		Metadata:  &PortalMetadata{},
	}))
}

func TestGetThreadWatermark(t *testing.T) {
	const threadID = "t.12345"
	prev := time.UnixMilli(1000)
	newer := time.UnixMilli(2000)
	tests := []struct {
		name     string
		seen     bool
		portal   bool
		mxid     id.RoomID
		latest   time.Time
		wantOK   bool
		wantPrev time.Time
	}{
		{name: "unseen thread", latest: newer},
		{name: "room exists", seen: true, portal: true, mxid: "!room:example.com", latest: newer, wantOK: true, wantPrev: prev},
		{name: "room deleted", seen: true, portal: true, latest: newer},
		{name: "portal row deleted", seen: true, latest: newer},
		{name: "room deleted without new messages", seen: true, portal: true, latest: prev, wantOK: true, wantPrev: prev},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gc := newTestClient(t)
			key := gc.makePortalKey(threadID)
			if tt.seen {
				gc.lastEvents[threadID] = prev
			}
			if tt.portal {
				insertPortal(t, gc, key, tt.mxid)
			}
			gotPrev, gotOK := gc.getThreadWatermark(t.Context(), threadID, key, tt.latest)
			require.Equal(t, tt.wantOK, gotOK)
			require.True(t, tt.wantPrev.Equal(gotPrev), "got watermark %s, want %s", gotPrev, tt.wantPrev)
		})
	}
}
