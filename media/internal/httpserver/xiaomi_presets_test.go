package httpserver

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ding-butler/mi-butler/media/internal/config"
	"github.com/ding-butler/mi-butler/media/internal/go2rtc"
	"github.com/ding-butler/mi-butler/media/internal/miaccount"
)

func TestXiaomiPresetsUsesOnlyBoundONVIFBridge(t *testing.T) {
	var saved, moved, removed bool
	bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var request struct {
			Body struct {
				Action struct {
					XMLName xml.Name
					Profile struct {
						XMLName xml.Name
						Value   string `xml:",chardata"`
					} `xml:"ProfileToken"`
					Name  string `xml:"PresetName"`
					Token string `xml:"PresetToken"`
				} `xml:",any"`
			} `xml:"Body"`
		}
		if err := xml.Unmarshal(raw, &request); err != nil {
			t.Errorf("invalid bridge XML: %v", err)
			return
		}
		action := request.Body.Action
		var body string
		switch {
		case action.XMLName.Local == "GetProfiles":
			body = `<GetProfilesResponse><Profiles token="unbound"/><Profiles token="cam&amp;profile"/></GetProfilesResponse>`
		case action.Profile.Value != "cam&profile" || action.Profile.XMLName.Space != "http://www.onvif.org/ver20/ptz/wsdl":
			t.Errorf("ONVIF activity did not use the bound profile: %s", raw)
		case action.XMLName.Local == "GetPresets":
			body = `<GetPresetsResponse><Preset token="test-door&amp;0"><Name>门口</Name></Preset></GetPresetsResponse>`
		case action.XMLName.Local == "SetPreset":
			saved = action.Name == "新位置" && action.Token == ""
			body = `<SetPresetResponse><PresetToken>new</PresetToken></SetPresetResponse>`
		case action.XMLName.Local == "GotoPreset":
			moved = action.Token == "test-door&0"
			body = `<GotoPresetResponse/>`
		case action.XMLName.Local == "RemovePreset":
			removed = action.Token == "test-door&0"
			body = `<RemovePresetResponse/>`
		default:
			t.Errorf("unexpected bridge request: %s", raw)
		}
		_, _ = io.WriteString(w, "<Envelope><Body>"+body+"</Body></Envelope>")
	}))
	defer bridge.Close()
	dir := t.TempDir()
	bin := filepath.Join(dir, "test-go2rtc")
	if err := os.WriteFile(bin, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	rtc := go2rtc.NewManager(bin, "127.0.0.1:1", ":8554", ":8555", filepath.Join(dir, "go2rtc.yml"), false)
	const source = "xiaomi://test-user:cn@192.0.2.2?did=bound-device&model=vendor.camera.unit"
	if _, err := rtc.UpsertStream("cam", source); err != nil {
		t.Fatal(err)
	}
	handler := New(config.Config{ServiceToken: "test-media-token", XiaomiPresetONVIF: `{"bound-device":{"url":"` + bridge.URL + `","profile":"cam&profile"}}`}, rtc, nil, nil, nil, nil)
	request := func(action miaccount.PresetAction, token string, hash string) (int, miaccount.PresetManagement) {
		t.Helper()
		payload, _ := json.Marshal(struct {
			Stream string `json:"stream_id"`
			Hash   string `json:"source_hash"`
			miaccount.PresetAction
		}{"cam", hash, action})
		r := httptest.NewRequest(http.MethodPost, "/streams/xiaomi-presets", strings.NewReader(string(payload)))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		var result miaccount.PresetManagement
		_ = json.Unmarshal(w.Body.Bytes(), &result)
		return w.Code, result
	}
	hash := sha256.Sum256([]byte(source))
	digest := hex.EncodeToString(hash[:])
	if status, _ := request(miaccount.PresetAction{Command: "list"}, "wrong", digest); status != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", status)
	}
	if _, result := request(miaccount.PresetAction{Command: "list"}, "test-media-token", strings.Repeat("0", 64)); result.Reason != "configuration_changed" {
		t.Fatalf("accepted stale source %+v", result)
	}
	_, result := request(miaccount.PresetAction{Command: "list"}, "test-media-token", digest)
	if result.Reason != "ready" || result.Provider != "onvif" || !result.CanSave || !result.CanMove || result.CanRename || len(result.Presets) != 1 {
		t.Fatalf("unexpected bridge result %+v", result)
	}
	for _, action := range []miaccount.PresetAction{
		{Command: "save", Name: "新位置"}, {Command: "goto", Token: "test-door&0"}, {Command: "remove", Token: "test-door&0"},
	} {
		action.Revision = result.Revision
		if _, accepted := request(action, "test-media-token", digest); accepted.Reason != "accepted" {
			t.Fatalf("%s not accepted: %+v", action.Command, accepted)
		}
	}
	if !saved || !moved || !removed {
		t.Fatal("bridge did not receive all three expected actions")
	}
	// Moving the stream ID to another camera also removes access to the old bridge.
	next := strings.Replace(source, "bound-device", "another-device", 1)
	if _, err := rtc.UpsertStream("cam", next); err != nil {
		t.Fatal(err)
	}
	hash = sha256.Sum256([]byte(next))
	if _, nextResult := request(miaccount.PresetAction{Command: "list"}, "test-media-token", hex.EncodeToString(hash[:])); nextResult.Provider == "onvif" {
		t.Fatal("old ONVIF bridge was reused for a different camera")
	}
}
