package miaccount

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestXiaomiPresetSpecReadsInstanceIDs(t *testing.T) {
	const instance = "urn:miot-spec-v2:device:camera:0000A01C:example-camera:3"
	for _, service := range []int{9, 10, 18, 27} {
		raw := fmt.Appendf(nil, `{"type":%q,"services":[{"iid":%d,"type":"urn:miot-spec-v2:service:camera-fav-area:000078C9:example:3","properties":[
			{"iid":4,"type":"urn:miot-spec-v2:property:fav-area:000001BA:example:3","format":"string","access":["read","write"]},
			{"iid":6,"type":"urn:miot-spec-v2:property:active-fav-area:000001BB:example:3","format":"uint8","access":["write"]}
		]}]}`, instance, service)
		spec, err := parseMiotPresetSpec(raw, instance)
		if err != nil || spec.list.SIID != service || spec.list.PIID != 4 || spec.active.PIID != 6 || !spec.canGoto || !spec.canEdit {
			t.Fatalf("service %d yielded %+v, %v", service, spec, err)
		}
	}
}

func TestXiaomiPresetMutationsVerifyExactTokenAndRevision(t *testing.T) {
	const firstSlot, unknownSlot = "0", "2"
	list := `[{"idx":2,"location":0,"name":"5a6i5Y6F","pos":[7,8],"extra":{"retained":true}}, {"idx":8,"name":"Other","pos":[4,6]}]`
	for _, tc := range []struct {
		name    string
		action  PresetAction
		changed bool
		expect  string
		writes  int
	}{
		{"goto slot zero", PresetAction{Command: "goto", Token: firstSlot}, false, "accepted", 1},
		{"unknown slot", PresetAction{Command: "goto", Token: unknownSlot}, false, "position_missing", 0},
		{"changed source", PresetAction{Command: "goto", Token: firstSlot}, true, "configuration_changed", 0},
		{"changed list", PresetAction{Command: "goto", Token: firstSlot, Revision: strings.Repeat("0", 64)}, false, "configuration_changed", 0},
		{"rename slot", PresetAction{Command: "rename", Token: firstSlot, Name: "新名称"}, false, "accepted", 1},
		{"remove slot", PresetAction{Command: "remove", Token: firstSlot}, false, "accepted", 1},
		{"unavailable capture", PresetAction{Command: "save", Name: "新位置"}, false, "operation_unavailable", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			action := tc.action
			manager, store := newPresetProbeFixture()
			lookup := func(_ context.Context, model string) (miotPresetSpec, string) {
				if model != "chuangmi.camera.029a02" {
					t.Fatalf("wrong model %q", model)
				}
				return miotPresetSpec{list: miotProperty{SIID: 18, PIID: 4}, active: miotProperty{SIID: 18, PIID: 6}, canEdit: true, canGoto: true}, ""
			}
			writes := 0
			transport := presetProbeTransport(func(req *http.Request) (*http.Response, error) {
				if req.URL.Host != "api.io.mi.com" || req.Method != http.MethodPost {
					t.Fatal("request escaped the bound Xiaomi endpoint")
				}
				key, property := decodeManagementProperty(t, req, store.creds.Ssecurity)
				if property.DID != "fixture-did" || property.SIID != 18 {
					t.Fatalf("request targeted the wrong device or service: %+v", property)
				}
				var result string
				switch req.URL.Path {
				case "/app/miotspec/prop/get":
					if property.PIID != 4 || len(property.Value) != 0 {
						t.Fatal("read contained a write or queried the wrong property")
					}
					encoded, _ := json.Marshal(list)
					result = fmt.Sprintf(`{"code":0,"result":[{"did":"fixture-did","siid":18,"piid":4,"code":0,"value":%s}]}`, encoded)
				case "/app/miotspec/prop/set":
					writes++
					switch action.Command {
					case "goto":
						if property.PIID != 6 || string(property.Value) != "0" {
							t.Fatalf("wrong activation property: %+v", property)
						}
					case "rename", "remove":
						var stringValue string
						var slots []map[string]json.RawMessage
						if property.PIID != 4 || json.Unmarshal(property.Value, &stringValue) != nil || json.Unmarshal([]byte(stringValue), &slots) != nil {
							t.Fatal("write did not preserve vendor list format")
						}
						if action.Command == "rename" {
							encodedName, _ := json.Marshal(base64.StdEncoding.EncodeToString([]byte(action.Name)))
							if len(slots) != 2 || string(slots[0]["name"]) != string(encodedName) || string(slots[0]["extra"]) != `{"retained":true}` ||
								string(slots[0]["pos"]) != "[7,8]" || string(slots[1]["idx"]) != "8" {
								t.Fatalf("rename changed other vendor fields: %s", stringValue)
							}
						} else if len(slots) != 1 || string(slots[0]["idx"]) != "8" {
							t.Fatalf("remove changed the wrong position: %s", stringValue)
						}
					default:
						t.Fatal("unexpected write")
					}
					result = `[{"did":"fixture-did","code":0}]`
				default:
					t.Fatalf("unexpected Xiaomi operation %s", req.URL.Path)
				}
				encrypted, _ := RC4Drop1024(key, []byte(result))
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(base64.StdEncoding.EncodeToString(encrypted)))}, nil
			})
			initial := manager.managePresets(context.Background(), presetProbeFixtureSource, PresetAction{Command: "list"}, func() bool { return true }, lookup, transport)
			if initial.Reason != "ready" || len(initial.Presets) != 2 || initial.Presets[0].Token != "0" || !initial.CanGoto || !initial.CanRename || initial.CanSave || writes != 0 {
				t.Fatalf("incorrect list capabilities %+v", initial)
			}
			if action.Revision == "" {
				action.Revision = initial.Revision
			}
			got := manager.managePresets(context.Background(), presetProbeFixtureSource, action, func() bool { return !tc.changed }, lookup, transport)
			if got.Reason != tc.expect || writes != tc.writes {
				t.Fatalf("got reason=%s, writes=%d, want %s, %d", got.Reason, writes, tc.expect, tc.writes)
			}
		})
	}
}

func decodeManagementProperty(t *testing.T, req *http.Request, security string) ([]byte, miotProperty) {
	t.Helper()
	body, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		t.Fatal(err)
	}
	nonce, err := SignedNonce(security, form.Get("_nonce"))
	if err != nil {
		t.Fatal(err)
	}
	key, err := base64.StdEncoding.DecodeString(nonce)
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, err := base64.StdEncoding.DecodeString(form.Get("data"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := RC4Drop1024(key, ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Params []miotProperty `json:"params"`
	}
	if json.Unmarshal(data, &envelope) != nil || len(envelope.Params) != 1 {
		t.Fatal("unexpected MIoT request")
	}
	return key, envelope.Params[0]
}
