package miaccount

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

const miotSpecURL = "https://miot-spec.org/miot-spec-v2"

type miotPresetSpec struct {
	list    miotProperty
	active  miotProperty
	canEdit bool
	canGoto bool
}

type miotInstance struct {
	Model   string `json:"model"`
	Type    string `json:"type"`
	Status  string `json:"status"`
	Version int    `json:"version"`
}

type presetSpecRegistry struct {
	mu       sync.Mutex
	models   map[string]miotInstance
	resolved map[string]miotPresetSpec
	expires  time.Time
}

var cameraPresetSpecs presetSpecRegistry

// The catalogue maps model names to full MIoT type URNs. Service and property
// IDs are instance-local, so they are resolved by their standard type names.
func (r *presetSpecRegistry) lookup(ctx context.Context, model string) (miotPresetSpec, string) {
	r.mu.Lock()
	if time.Now().After(r.expires) {
		if err := r.refreshCatalogue(ctx); err != nil && r.models == nil {
			r.mu.Unlock()
			return miotPresetSpec{}, "catalogue_unavailable"
		}
	}
	cached, cachedOK := r.resolved[model]
	instance, instanceOK := r.models[model]
	r.mu.Unlock()
	if cachedOK {
		return cached, ""
	}
	if !instanceOK {
		return miotPresetSpec{}, "model_not_in_catalogue"
	}

	var raw json.RawMessage
	if err := loadMiotSpec(ctx, "/instance?type="+url.QueryEscape(instance.Type), 1<<20, &raw); err != nil {
		return miotPresetSpec{}, "catalogue_unavailable"
	}
	spec, err := parseMiotPresetSpec(raw, instance.Type)
	if err != nil {
		return miotPresetSpec{}, "catalogue_unavailable"
	}
	r.mu.Lock()
	if r.models[model].Type == instance.Type {
		r.resolved[model] = spec
	}
	r.mu.Unlock()
	return spec, ""
}

// The caller holds the registry lock so a cold start downloads the directory
// once. Model specifications are fetched outside that lock.
func (r *presetSpecRegistry) refreshCatalogue(ctx context.Context) error {
	var catalogue struct {
		Instances []miotInstance `json:"instances"`
	}
	if err := loadMiotSpec(ctx, "/instances?status=all", 16<<20, &catalogue); err != nil || len(catalogue.Instances) == 0 {
		if r.models != nil {
			r.expires = time.Now().Add(time.Minute)
		}
		return errors.New("MIoT catalogue unavailable")
	}
	models := make(map[string]miotInstance)
	for _, entry := range catalogue.Instances {
		camera := strings.HasPrefix(entry.Type, "urn:miot-spec-v2:device:camera:") ||
			strings.Contains(entry.Model, ".camera.") || strings.Contains(entry.Model, ".doorbell.")
		if !camera || !strings.HasPrefix(entry.Type, "urn:miot-spec-v2:device:") || (entry.Status != "released" && entry.Status != "debug") {
			continue
		}
		previous, found := models[entry.Model]
		if !found || entry.Status == "released" && previous.Status != "released" || entry.Status == previous.Status && entry.Version > previous.Version {
			models[entry.Model] = entry
		}
	}
	for model := range r.resolved {
		if models[model].Type != r.models[model].Type {
			delete(r.resolved, model)
		}
	}
	if r.resolved == nil {
		r.resolved = make(map[string]miotPresetSpec)
	}
	r.models = models
	r.expires = time.Now().Add(24 * time.Hour)
	return nil
}

func loadMiotSpec(ctx context.Context, path string, limit int64, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, miotSpecURL+path, nil)
	if err != nil {
		return err
	}
	client := http.Client{Timeout: 6 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New("MIoT catalogue unavailable")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(body)) > limit {
		return errors.New("invalid MIoT catalogue response")
	}
	return json.Unmarshal(body, out)
}

func parseMiotPresetSpec(raw []byte, instanceType string) (miotPresetSpec, error) {
	var instance struct {
		Type     string `json:"type"`
		Services []struct {
			IID        int    `json:"iid"`
			Type       string `json:"type"`
			Properties []struct {
				IID    int      `json:"iid"`
				Type   string   `json:"type"`
				Format string   `json:"format"`
				Access []string `json:"access"`
			} `json:"properties"`
		} `json:"services"`
	}
	if json.Unmarshal(raw, &instance) != nil || instance.Type != instanceType || len(instance.Services) == 0 {
		return miotPresetSpec{}, errors.New("invalid MIoT instance")
	}
	for _, service := range instance.Services {
		if service.IID <= 0 || !strings.HasPrefix(service.Type, "urn:miot-spec-v2:service:camera-fav-area:") {
			continue
		}
		var spec miotPresetSpec
		for _, property := range service.Properties {
			if property.IID <= 0 {
				continue
			}
			switch {
			case strings.HasPrefix(property.Type, "urn:miot-spec-v2:property:fav-area:") && property.Format == "string" && slices.Contains(property.Access, "read"):
				spec.list = miotProperty{SIID: service.IID, PIID: property.IID}
				spec.canEdit = slices.Contains(property.Access, "write")
			case strings.HasPrefix(property.Type, "urn:miot-spec-v2:property:active-fav-area:") && property.Format == "uint8":
				spec.active = miotProperty{SIID: service.IID, PIID: property.IID}
				spec.canGoto = slices.Contains(property.Access, "write")
			}
		}
		if spec.list.PIID != 0 {
			return spec, nil
		}
	}
	return miotPresetSpec{}, nil
}
