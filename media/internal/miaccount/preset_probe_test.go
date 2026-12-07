package miaccount

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

const presetProbeFixtureSource = "xiaomi://test-fixture-user:cn@192.0.2.1?did=fixture-did&model=chuangmi.camera.029a02"

type presetProbeTransport func(*http.Request) (*http.Response, error)

func (f presetProbeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type presetProbeCredentialStore struct {
	creds                *Creds
	err                  error
	loads, saves, clears int
}

func (s *presetProbeCredentialStore) Load() (*Creds, error) { s.loads++; return s.creds, s.err }
func (s *presetProbeCredentialStore) Save(Creds) error {
	s.saves++
	return errors.New("unexpected credential write")
}
func (s *presetProbeCredentialStore) Clear() error {
	s.clears++
	return errors.New("unexpected credential removal")
}

func newPresetProbeFixture() (*Manager, *presetProbeCredentialStore) {
	s := &presetProbeCredentialStore{creds: &Creds{
		UserID: "test-fixture-user", ServiceToken: "test-fixture-service-token",
		Ssecurity: base64.StdEncoding.EncodeToString([]byte("test-fixture-security")), PassToken: "test-must-not-be-used",
	}}
	return &Manager{store: s}, s
}

func presetProbeFixtureResponse(list string) string {
	value, _ := json.Marshal(list)
	return fmt.Sprintf(`{"code":0,"result":[{"did":"fixture-did","siid":10,"piid":1,"code":0,"value":%s}]}`, value)
}

// fixtureCloud independently decodes the request so protocol changes cannot
// silently turn this probe into another property query or a state-changing call.
func fixturePresetCloud(t *testing.T, plaintext string, calls *int) http.RoundTripper {
	t.Helper()
	return presetProbeTransport(func(req *http.Request) (*http.Response, error) {
		*calls++
		if req.Method != http.MethodPost || req.URL.Scheme != "https" || req.URL.Host != "api.io.mi.com" ||
			req.URL.Path != "/app/miotspec/prop/get" || req.URL.RawQuery != "" {
			t.Errorf("unexpected probe method or destination")
		}
		if req.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			t.Error("missing form content type")
		}
		for name, expected := range map[string]string{"userId": "test-fixture-user", "serviceToken": "test-fixture-service-token"} {
			cookie, err := req.Cookie(name)
			if err != nil || cookie.Value != expected {
				t.Errorf("missing or incorrect %s cookie", name)
			}
		}
		if _, err := req.Cookie("passToken"); err == nil {
			t.Error("probe must not send passToken")
		}
		body, _ := io.ReadAll(req.Body)
		form, err := url.ParseQuery(string(body))
		if err != nil {
			t.Fatal(err)
		}
		if len(form) != 4 || form.Get("ssecurity") != "" {
			t.Error("unexpected encrypted form fields")
		}
		security := base64.StdEncoding.EncodeToString([]byte("test-fixture-security"))
		signedNonce, err := SignedNonce(security, form.Get("_nonce"))
		if err != nil {
			t.Fatal(err)
		}
		key, _ := base64.StdEncoding.DecodeString(signedNonce)
		ciphertext, err := base64.StdEncoding.DecodeString(form.Get("data"))
		if err != nil {
			t.Fatal(err)
		}
		data, _ := RC4Drop1024(key, ciphertext)
		var parsed map[string]json.RawMessage
		if err := json.Unmarshal(data, &parsed); err != nil || len(parsed) != 1 {
			t.Fatal("unexpected request envelope")
		}
		var params []map[string]any
		if json.Unmarshal(parsed["params"], &params) != nil || len(params) != 1 || len(params[0]) != 3 ||
			params[0]["did"] != "fixture-did" || params[0]["siid"] != float64(10) || params[0]["piid"] != float64(1) {
			t.Fatal("probe must read exactly siid=10, piid=1 once for the registered device")
		}
		hashCiphertext, _ := base64.StdEncoding.DecodeString(form.Get("rc4_hash__"))
		hash, _ := RC4Drop1024(key, hashCiphertext)
		if string(hash) != EncSignature("POST", "/miotspec/prop/get", signedNonce, []string{"data=" + string(data)}) {
			t.Error("incorrect plaintext request hash")
		}
		if form.Get("signature") != EncSignature("POST", "/miotspec/prop/get", signedNonce,
			[]string{"data=" + form.Get("data"), "rc4_hash__=" + form.Get("rc4_hash__")}) {
			t.Error("incorrect encrypted request signature")
		}
		encryptedResponse, _ := RC4Drop1024(key, []byte(plaintext))
		return &http.Response{StatusCode: 200, Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(base64.StdEncoding.EncodeToString(encryptedResponse)))}, nil
	})
}

func TestPresetProbeReadsOnePropertyWithoutMutatingCredentials(t *testing.T) {
	for _, model := range []string{"chuangmi.camera.029a02", "chuangmi.camera.039a01", "vendor.camera.unverified"} {
		t.Run(model, func(t *testing.T) {
			m, store := newPresetProbeFixture()
			calls := 0
			transport := fixturePresetCloud(t, presetProbeFixtureResponse(`[{"idx":0,"name":"客厅"},{"location":7,"name":"V2luZG93"}]`), &calls)
			source := strings.Replace(presetProbeFixtureSource, "chuangmi.camera.029a02", model, 1)
			got := m.probePresets(context.Background(), source, transport)
			if got.Status != "supported" || got.Reason != "presets_found" || got.Model != model || calls != 1 {
				t.Fatalf("unexpected evidence: %+v calls=%d", got, calls)
			}
			want := []PresetProbeItem{{Token: strconv.Itoa(0), Name: "客厅"}, {Token: strconv.Itoa(7), Name: "Window"}}
			if !reflect.DeepEqual(got.Presets, want) {
				t.Fatalf("presets=%+v", got.Presets)
			}
			if got.Capabilities != (PresetProbeCapabilities{List: "supported", Goto: "unknown", Set: "unknown", Remove: "unknown"}) {
				t.Fatalf("listing must not imply movement or write support: %+v", got.Capabilities)
			}
			if got.CheckedAt.IsZero() || got.Source != "xiaomi_miot" || len(got.Warnings) == 0 {
				t.Fatal("missing evidence metadata")
			}
			if store.loads != 1 || store.saves != 0 || store.clears != 0 || m.cached.PassToken != "test-must-not-be-used" {
				t.Fatal("read-only probe changed credentials")
			}
		})
	}
}

func TestPresetProbeEmptyListDoesNotMeanUnsupportedHardware(t *testing.T) {
	m, _ := newPresetProbeFixture()
	calls := 0
	got := m.probePresets(context.Background(), presetProbeFixtureSource, fixturePresetCloud(t, presetProbeFixtureResponse(`[]`), &calls))
	if got.Status != "unknown" || got.Reason != "empty_list" || got.Capabilities.List != "supported" || got.Presets == nil || calls != 1 {
		t.Fatalf("empty list misclassified: %+v", got)
	}
}

func TestPresetProbeCloudAndPropertyErrorsAreConservativeAndSanitized(t *testing.T) {
	for _, tc := range []struct{ name, payload, reason, list string }{
		{"service missing", `{"code":0,"result":[{"did":"fixture-did","siid":10,"piid":1,"code":-704040002,"message":"test-private-secret"}]}`, "property_unsupported", "unsupported"},
		{"property missing", `{"code":0,"result":[{"did":"fixture-did","siid":10,"piid":1,"code":-704040003,"message":"test-private-secret"}]}`, "property_unsupported", "unsupported"},
		{"legacy property missing", `{"code":0,"result":[{"did":"fixture-did","siid":10,"piid":1,"code":-704030003,"message":"test-private-secret"}]}`, "property_unsupported", "unsupported"},
		{"offline", `{"code":0,"result":[{"did":"fixture-did","siid":10,"piid":1,"code":-704042011,"message":"test-private-secret"}]}`, "device_offline", "unknown"},
		{"unknown property error", `{"code":0,"result":[{"did":"fixture-did","siid":10,"piid":1,"code":12345,"message":"test-private-secret"}]}`, "cloud_error", "unknown"},
		{"authentication", `{"code":401,"message":"test-private-secret","result":null}`, "auth_failed", "unknown"},
		{"outer failure", `{"code":-1,"message":"test-private-secret","result":null}`, "cloud_error", "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := newPresetProbeFixture()
			calls := 0
			got := m.probePresets(context.Background(), presetProbeFixtureSource, fixturePresetCloud(t, tc.payload, &calls))
			if got.Status != "unknown" || got.Reason != tc.reason || got.Capabilities.List != tc.list || calls != 1 {
				t.Fatalf("misclassified %+v", got)
			}
			serialized, _ := json.Marshal(got)
			for _, secret := range []string{"test-fixture-user", "fixture-did", "test-fixture-service-token", "test-fixture-security", "test-private-secret", "192.0.2.1", "xiaomi://"} {
				if strings.Contains(string(serialized), secret) {
					t.Fatalf("response exposed private source or cloud details: %s", secret)
				}
			}
		})
	}
}

func TestPresetProbeRejectsMalformedOrUnassociatedResponses(t *testing.T) {
	valid := presetProbeFixtureResponse(`[{"idx":1,"name":"Home"}]`)
	for _, payload := range []string{
		`null`, `{}`, `{"code":0}`, `{"code":0,"result":null}`, `{"code":0,"result":[]}`,
		strings.Replace(valid, `"fixture-did"`, `"other-device"`, 1),
		strings.Replace(valid, `"siid":10`, `"siid":9`, 1),
		strings.Replace(valid, `"piid":1`, `"piid":2`, 1),
		strings.Replace(valid, `"did":"fixture-did",`, ``, 1),
		strings.Replace(valid, `"siid":10,`, ``, 1),
		strings.Replace(valid, `"piid":1,`, ``, 1),
		strings.Replace(valid, `"code":0,`, ``, 1),
		strings.Replace(valid, `"piid":1`, `"piid":"1"`, 1),
		strings.Replace(valid, `"code":0,"value"`, `"value"`, 1),
		strings.TrimSuffix(valid, `]}`) + `, {"did":"fixture-did","siid":10,"piid":1,"code":0}]}`,
		valid + `{}`,
	} {
		m, _ := newPresetProbeFixture()
		calls := 0
		got := m.probePresets(context.Background(), presetProbeFixtureSource, fixturePresetCloud(t, payload, &calls))
		if got.Status != "unknown" || got.Reason != "invalid_response" || got.Capabilities.List != "unknown" {
			t.Fatalf("accepted malformed response: %s -> %+v", payload, got)
		}
	}
}

func TestPresetProbeStrictListStructure(t *testing.T) {
	for _, list := range []string{
		`null`, `{}`, `[{}]`, `[{"name":"Home"}]`,
		`[{"idx":-1,"name":"Home"}]`, `[{"idx":65,"name":"Home"}]`, `[{"idx":1.5,"name":"Home"}]`,
		`[{"idx":1,"name":"Home"},{"location":1,"name":"Window"}]`,
		`[{"idx":1,"name":"bad\nname"}]`, `[{"idx":1,"name":"Home\n"}]`,
		`[{"idx":"1","name":"Home"}]`, `[{"idx":1,"name":{}}]`, `[{"idx":1,"name":null}]`, `[{"idx":1,"name":42}]`,
		`[{"idx":1,"name":"` + strings.Repeat("n", 129) + `"}]`,
	} {
		value, _ := json.Marshal(list)
		if _, reason := parsePresetProbeList(value); reason != "invalid_response" {
			t.Fatalf("accepted unknown list structure: %s", list)
		}
	}
	for _, raw := range []string{`[]`, `null`, `{}`, `123`} {
		if _, reason := parsePresetProbeList([]byte(raw)); reason != "invalid_response" {
			t.Fatalf("property must be JSON-encoded string, got %s", raw)
		}
	}
	value, _ := json.Marshal(`[{"location":0,"idx":9,"name":"Home"},{"idx":64,"name":"5a625bqt"}]`)
	got, reason := parsePresetProbeList(value)
	if reason != "presets_found" || got[0].Token != "0" || got[0].Name != "Home" || got[1].Name != "家庭" {
		t.Fatalf("known list forms rejected: %+v %s", got, reason)
	}
}

func TestPresetProbeDisplaysValidUnnamedLocations(t *testing.T) {
	m, _ := newPresetProbeFixture()
	calls := 0
	got := m.probePresets(context.Background(), presetProbeFixtureSource, fixturePresetCloud(t,
		presetProbeFixtureResponse(`[{"location":0},{"idx":2,"name":""},{"idx":7,"name":"   "},{"idx":8,"name":"Window"}]`), &calls))
	want := []PresetProbeItem{
		{Token: strconv.Itoa(0), Name: "未命名位置 #0"},
		{Token: strconv.Itoa(2), Name: "未命名位置 #2"},
		{Token: strconv.Itoa(7), Name: "未命名位置 #7"},
		{Token: strconv.Itoa(8), Name: "Window"},
	}
	if got.Status != "supported" || got.Capabilities.List != "supported" || got.Reason != "presets_found" ||
		!reflect.DeepEqual(got.Presets, want) || calls != 1 {
		t.Fatalf("valid unnamed positions were lost: %+v", got)
	}
}

func TestPresetProbePreflightDoesNotMakeRequests(t *testing.T) {
	for _, tc := range []struct {
		name, source, reason string
		change               func(*presetProbeCredentialStore)
	}{
		{"rtsp", "rtsp://192.0.2.1/video", "invalid_source", nil},
		{"invalid URL", "xiaomi://%", "invalid_source", nil},
		{"no account", "xiaomi://192.0.2.1?did=fixture-did&model=vendor.camera.one", "invalid_source", nil},
		{"missing device", "xiaomi://test-fixture-user:cn@192.0.2.1?model=vendor.camera.one", "invalid_source", nil},
		{"duplicate device", presetProbeFixtureSource + "&did=other", "invalid_source", nil},
		{"missing model", "xiaomi://test-fixture-user:cn@192.0.2.1?did=fixture-did", "model_unknown", nil},
		{"invalid model", strings.Replace(presetProbeFixtureSource, "chuangmi.camera.029a02", "https://private.example/token", 1), "model_unknown", nil},
		{"unknown region", strings.Replace(presetProbeFixtureSource, ":cn@", ":evil.example@", 1), "region_unsupported", nil},
		{"account mismatch", strings.Replace(presetProbeFixtureSource, "test-fixture-user:", "test-other-user:", 1), "account_mismatch", nil},
		{"no saved creds", presetProbeFixtureSource, "credentials_missing", func(s *presetProbeCredentialStore) { s.err = errors.New("test-private-secret"); s.creds = nil }},
		{"invalid security", presetProbeFixtureSource, "credentials_invalid", func(s *presetProbeCredentialStore) { s.creds.Ssecurity = "%%%test-private-secret" }},
		{"missing service token", presetProbeFixtureSource, "credentials_invalid", func(s *presetProbeCredentialStore) { s.creds.ServiceToken = "" }},
		{"cookie injection", presetProbeFixtureSource, "credentials_invalid", func(s *presetProbeCredentialStore) { s.creds.ServiceToken = "test-a; passToken=test-private-secret" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, store := newPresetProbeFixture()
			if tc.change != nil {
				tc.change(store)
			}
			got := m.probePresets(context.Background(), tc.source, presetProbeTransport(func(*http.Request) (*http.Response, error) {
				t.Fatal("preflight failure sent a cloud request")
				return nil, nil
			}))
			if got.Reason != tc.reason || got.Status != "unknown" || store.saves != 0 || store.clears != 0 {
				t.Fatalf("unexpected preflight result: %+v", got)
			}
			encoded, _ := json.Marshal(got)
			if strings.Contains(string(encoded), "test-private-secret") {
				t.Fatal("preflight error leaked source or credentials")
			}
		})
	}
}

func TestPresetProbeResponseLimitsAndHTTPFailures(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		body, reason string
	}{
		{"unauthorized", 401, "test-private-secret", "auth_failed"},
		{"forbidden", 403, "test-private-secret", "auth_failed"},
		{"server error", 500, "test-private-secret", "cloud_error"},
		{"oversized", 200, strings.Repeat("A", presetProbeMaxResponse+1), "invalid_response"},
		{"invalid encoding", 200, "not encrypted test-private-secret", "invalid_response"},
		{"redirect", 302, "", "cloud_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := newPresetProbeFixture()
			calls := 0
			got := m.probePresets(context.Background(), presetProbeFixtureSource, presetProbeTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls > 1 {
					t.Fatal("probe retried or followed redirect")
				}
				return &http.Response{StatusCode: tc.status, Header: http.Header{"Location": []string{"https://private.example/steal"}}, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			}))
			if got.Reason != tc.reason || got.Status != "unknown" || calls != 1 {
				t.Fatalf("unexpected HTTP outcome: %+v calls=%d", got, calls)
			}
		})
	}
}

func TestPresetProbeTimeoutCancellationAndTransportError(t *testing.T) {
	m, _ := newPresetProbeFixture()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel()
	got := m.probePresets(ctx, presetProbeFixtureSource, presetProbeTransport(func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	}))
	if got.Reason != "timeout" || got.Status != "unknown" {
		t.Fatalf("timeout result: %+v", got)
	}
	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	got = m.probePresets(ctx, presetProbeFixtureSource, presetProbeTransport(func(req *http.Request) (*http.Response, error) {
		t.Fatal("cancelled probe sent request")
		return nil, nil
	}))
	if got.Reason != "cancelled" {
		t.Fatalf("cancellation result: %+v", got)
	}
	got = m.probePresets(context.Background(), presetProbeFixtureSource, presetProbeTransport(func(req *http.Request) (*http.Response, error) {
		return nil, errors.New("test-private-secret: fixture-did service-token")
	}))
	if got.Reason != "cloud_error" || strings.Contains(got.Message, "test-private-secret") {
		t.Fatalf("transport error not sanitized: %+v", got)
	}
}

func TestPresetProbeRegionUsesOnlyFixedCloudHosts(t *testing.T) {
	for _, region := range []string{"", "cn", "de", "i2", "ru", "sg", "us"} {
		src, reason := parsePresetProbeSource(strings.Replace(presetProbeFixtureSource, ":cn@", ":"+region+"@", 1))
		if reason != "" {
			t.Fatalf("region %s rejected", region)
		}
		want := "https://api.io.mi.com/app"
		if region != "" && region != "cn" {
			want = "https://" + region + ".api.io.mi.com/app"
		}
		if src.baseURL != want {
			t.Fatalf("unexpected fixed base for region %s", region)
		}
	}
}
