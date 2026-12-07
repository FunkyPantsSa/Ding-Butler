package miaccount

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	miotSetPropertyPath = "/miotspec/prop/set"
	subdeviceListPath   = "/home/device_list"
)

type PresetAction struct {
	Command  string `json:"command"`
	Token    string `json:"token,omitempty"`
	Name     string `json:"name,omitempty"`
	Revision string `json:"revision,omitempty"`
	Binding  string `json:"binding,omitempty"`
}

type PresetManagement struct {
	Provider  string            `json:"provider"`
	Binding   string            `json:"binding,omitempty"`
	Reason    string            `json:"reason"`
	Revision  string            `json:"revision,omitempty"`
	Presets   []PresetProbeItem `json:"presets"`
	CanGoto   bool              `json:"can_goto"`
	CanSave   bool              `json:"can_save"`
	CanRename bool              `json:"can_rename"`
	CanRemove bool              `json:"can_remove"`
	CanMove   bool              `json:"can_move"`
}

func (a PresetAction) Valid() bool {
	tokenOK := len(a.Token) > 0 && len(a.Token) <= 256 && strings.IndexFunc(a.Token, unicode.IsControl) < 0 && utf8.ValidString(a.Token)
	nameOK := len(a.Name) > 0 && len(a.Name) <= 96 && utf8.ValidString(a.Name) && strings.TrimSpace(a.Name) == a.Name && strings.IndexFunc(a.Name, func(r rune) bool { return !unicode.IsPrint(r) }) < 0
	revisionOK := len(a.Revision) == sha256.Size*2
	switch a.Command {
	case "list":
		return a.Token == "" && a.Name == "" && a.Revision == ""
	case "goto", "remove":
		return tokenOK && a.Name == "" && revisionOK
	case "rename":
		return tokenOK && nameOK && revisionOK
	case "save":
		return a.Token == "" && nameOK && revisionOK
	case "up", "down", "left", "right", "stop":
		return a.Token == "" && a.Name == "" && revisionOK
	default:
		return false
	}
}

func NewPresetManagement(provider, reason string) PresetManagement {
	return PresetManagement{Provider: provider, Reason: reason, Presets: []PresetProbeItem{}}
}

func PresetDevice(source string) (string, bool) {
	u, err := url.Parse(source)
	if err != nil || u.Scheme != "xiaomi" || u.Hostname() == "" {
		return "", false
	}
	query, err := url.ParseQuery(u.RawQuery)
	ids := query["did"]
	if err != nil || len(ids) != 1 || !presetProbeIdentifier.MatchString(ids[0]) {
		return "", false
	}
	if entries := query["subdid"]; len(entries) != 0 {
		if len(entries) != 1 || !presetProbeIdentifier.MatchString(entries[0]) {
			return "", false
		}
		return entries[0], true
	}
	return ids[0], true
}

func PresetRevision(source, provider string, value []byte) string {
	hash := sha256.New()
	hash.Write([]byte(source))
	hash.Write([]byte{0})
	hash.Write([]byte(provider))
	hash.Write([]byte{0})
	hash.Write(value)
	return hex.EncodeToString(hash.Sum(nil))
}

func (m *Manager) ManagePresets(ctx context.Context, source string, action PresetAction, stillBound func() bool) PresetManagement {
	return m.managePresets(ctx, source, action, stillBound, cameraPresetSpecs.lookup, http.DefaultTransport)
}

func (m *Manager) managePresets(ctx context.Context, source string, action PresetAction, stillBound func() bool,
	lookup func(context.Context, string) (miotPresetSpec, string), transport http.RoundTripper) PresetManagement {
	result := NewPresetManagement("xiaomi_miot", "ready")
	fail := func(reason string) PresetManagement { return NewPresetManagement(result.Provider, reason) }
	src, reason := parsePresetProbeSource(source)
	if reason != "" {
		return fail(reason)
	}
	did, valid := PresetDevice(source)
	if !valid {
		return fail("invalid_source")
	}
	creds, reason := m.presetCredentials(ctx, src)
	if reason != "" {
		return fail(reason)
	}
	if did != src.did {
		model, reason := lookupXiaomiSubdevice(ctx, src, creds, transport, did)
		if reason != "" {
			return fail(reason)
		}
		src.did, src.model = did, model
	}
	spec, reason := lookup(ctx, src.model)
	if reason != "" {
		return fail(reason)
	}
	if spec.list.PIID == 0 {
		return fail("property_unsupported")
	}
	spec.list.DID, spec.active.DID = src.did, src.did
	value, reason := queryPresetProperty(ctx, src, creds, transport, presetProbePath, spec.list)
	if reason != "" {
		return fail(reason)
	}
	items, reason := parsePresetProbeList(value)
	if reason != "presets_found" && reason != "empty_list" {
		return fail(reason)
	}
	var encoded string
	_ = json.Unmarshal(value, &encoded)
	var entries []map[string]json.RawMessage
	if json.Unmarshal([]byte(encoded), &entries) != nil {
		return fail("invalid_response")
	}
	result.Presets = items
	result.Revision = PresetRevision(source, result.Provider, []byte(encoded))
	result.Binding = PresetRevision(source, result.Provider, []byte(src.model))
	result.CanGoto = spec.canGoto
	result.CanRename, result.CanRemove = spec.canEdit, spec.canEdit
	if action.Command == "list" {
		return result
	}
	if result.Revision != action.Revision || action.Binding != "" && action.Binding != result.Binding {
		return fail("configuration_changed")
	}
	index := slices.IndexFunc(items, func(item PresetProbeItem) bool { return item.Token == action.Token })
	var property miotProperty
	switch action.Command {
	case "goto":
		if !result.CanGoto {
			return fail("operation_unavailable")
		}
		if index < 0 {
			return fail("position_missing")
		}
		property = spec.active
		property.Value = json.RawMessage(items[index].Token)
	case "rename", "remove":
		if !spec.canEdit {
			return fail("operation_unavailable")
		}
		if index < 0 {
			return fail("position_missing")
		}
		if action.Command == "rename" {
			entries[index]["name"] = miotPresetName(entries[index]["name"], action.Name)
		} else {
			entries = slices.Delete(entries, index, index+1)
		}
		updated, _ := json.Marshal(entries)
		property = spec.list
		property.Value, _ = json.Marshal(string(updated))
	default:
		return fail("operation_unavailable")
	}
	if !stillBound() {
		return fail("configuration_changed")
	}
	_, reason = queryPresetProperty(ctx, src, creds, transport, miotSetPropertyPath, property)
	switch reason {
	case "":
	case "timeout", "cancelled", "invalid_response", "cloud_error":
		return fail("action_unconfirmed")
	default:
		return fail(reason)
	}
	return NewPresetManagement(result.Provider, "accepted")
}

// The vendor string can use plain text or Base64. Keep the existing convention
// for the renamed entry and preserve every other field in the vendor list.
func miotPresetName(previous json.RawMessage, name string) json.RawMessage {
	var oldName string
	_ = json.Unmarshal(previous, &oldName)
	if decoded, err := base64.StdEncoding.DecodeString(oldName); err == nil && len(decoded) > 0 && utf8.Valid(decoded) &&
		strings.IndexFunc(string(decoded), func(r rune) bool { return !unicode.IsPrint(r) }) < 0 {
		name = base64.StdEncoding.EncodeToString([]byte(name))
	}
	value, _ := json.Marshal(name)
	return value
}

func queryPresetProperty(ctx context.Context, src presetProbeSource, creds *Creds, transport http.RoundTripper, path string, property miotProperty) (json.RawMessage, string) {
	raw, reason := requestMIoTProperties(ctx, src, creds, transport, path, []miotProperty{property})
	if reason != "" {
		return nil, reason
	}
	raw = bytes.TrimSpace(raw)
	var items []miotProperty
	if len(raw) > 0 && raw[0] == '[' {
		if json.Unmarshal(raw, &items) != nil {
			return nil, "invalid_response"
		}
	} else {
		var envelope struct {
			Code   *int           `json:"code"`
			Result []miotProperty `json:"result"`
		}
		if json.Unmarshal(raw, &envelope) != nil || envelope.Code == nil {
			return nil, "invalid_response"
		}
		if *envelope.Code != 0 {
			return nil, presetProbeCodeReason(*envelope.Code)
		}
		items = envelope.Result
	}
	if len(items) != 1 {
		return nil, "invalid_response"
	}
	item := items[0]
	if item.Code == nil || (item.DID != "" && item.DID != property.DID) ||
		(item.SIID != 0 && item.SIID != property.SIID) || (item.PIID != 0 && item.PIID != property.PIID) {
		return nil, "invalid_response"
	}
	if *item.Code != 0 {
		return nil, presetProbeCodeReason(*item.Code)
	}
	if path == presetProbePath && (len(item.Value) == 0 || bytes.Equal(item.Value, []byte("null"))) {
		return nil, "invalid_response"
	}
	return item.Value, ""
}

// A hub source describes the relay. Resolve the child by its exact cloud
// device ID before applying a child-specific specification.
func lookupXiaomiSubdevice(ctx context.Context, src presetProbeSource, creds *Creds, transport http.RoundTripper, child string) (string, string) {
	raw, reason := requestXiaomiCloud(ctx, src, creds, transport, subdeviceListPath,
		[]byte(`{"getVirtualModel":true,"getHuamiDevices":1,"get_split_device":true,"support_smart_home":true}`))
	if reason != "" {
		return "", reason
	}
	var envelope struct {
		Code   *int `json:"code"`
		Result struct {
			List []MiDevice `json:"list"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &envelope) != nil || envelope.Code == nil {
		return "", "invalid_response"
	}
	if *envelope.Code != 0 {
		return "", presetProbeCodeReason(*envelope.Code)
	}
	match := ""
	for _, device := range envelope.Result.List {
		if device.DID == child && presetProbeModel.MatchString(device.Model) {
			if match != "" && match != device.Model {
				return "", "child_model_unknown"
			}
			match = device.Model
		}
	}
	if match == "" {
		return "", "child_model_unknown"
	}
	return match, ""
}
