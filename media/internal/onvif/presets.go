package onvif

import (
	"context"
	"encoding/xml"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const ptzWSDL = "http://www.onvif.org/ver20/ptz/wsdl"

type Preset struct {
	Token string `xml:"token,attr" json:"token"`
	Name  string `xml:"Name" json:"name"`
}

type PresetBridge struct {
	client  *Client
	profile string
}

// A bridge is configured for a physical camera. A multi-profile endpoint
// requires an explicit profile, so a preset command cannot target the first
// camera on a shared gateway by accident.
func NewPresetBridge(base, profile string) (*PresetBridge, error) {
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil ||
		u.Fragment != "" || u.RawQuery != "" || u.ForceQuery || u.Opaque != "" {
		return nil, errors.New("invalid ONVIF bridge URL")
	}
	client := NewClient(u.String(), false)
	client.httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &PresetBridge{client: client, profile: profile}, nil
}

func (b *PresetBridge) Profile(ctx context.Context) (string, error) {
	const mediaWSDL = "http://www.onvif.org/ver20/media/wsdl"
	raw, err := b.client.soap(ctx, "/onvif/media_service", `<GetProfiles xmlns="`+mediaWSDL+`"/>`, mediaWSDL+"/GetProfiles")
	if err != nil {
		return "", err
	}
	var response struct {
		Fault    *struct{} `xml:"Body>Fault"`
		Profiles []struct {
			Token string `xml:"token,attr"`
		} `xml:"Body>GetProfilesResponse>Profiles"`
	}
	if xml.Unmarshal([]byte(raw), &response) != nil || response.Fault != nil {
		return "", errors.New("invalid ONVIF profiles")
	}
	if b.profile == "" && len(response.Profiles) == 1 && response.Profiles[0].Token != "" {
		return response.Profiles[0].Token, nil
	}
	for _, profile := range response.Profiles {
		if b.profile != "" && profile.Token == b.profile {
			return profile.Token, nil
		}
	}
	return "", errors.New("ONVIF profile not uniquely bound")
}

func (b *PresetBridge) List(ctx context.Context, profile string) ([]Preset, error) {
	raw, err := b.request(ctx, profile, "GetPresets", "", "")
	if err != nil {
		return nil, err
	}
	var response struct {
		Body *struct {
			Presets []Preset `xml:"Preset"`
		} `xml:"Body>GetPresetsResponse"`
	}
	if xml.Unmarshal([]byte(raw), &response) != nil || response.Body == nil || len(response.Body.Presets) > 128 {
		return nil, errors.New("invalid ONVIF preset list")
	}
	return response.Body.Presets, nil
}

func (b *PresetBridge) Apply(ctx context.Context, profile, command, token, name string) error {
	var action string
	switch command {
	case "goto":
		action = "GotoPreset"
	case "save":
		action = "SetPreset"
	case "remove":
		action = "RemovePreset"
	default:
		return errors.New("unsupported ONVIF preset command")
	}
	raw, err := b.request(ctx, profile, action, token, name)
	if err != nil {
		return err
	}
	var response struct {
		Body struct {
			Result struct {
				XMLName xml.Name
				Token   string `xml:"PresetToken"`
			} `xml:",any"`
		} `xml:"Body"`
	}
	if xml.Unmarshal([]byte(raw), &response) != nil || response.Body.Result.XMLName.Local != action+"Response" ||
		(action == "SetPreset" && strings.TrimSpace(response.Body.Result.Token) == "") {
		return errors.New("ONVIF preset command not acknowledged")
	}
	return nil
}

func (b *PresetBridge) Move(ctx context.Context, profile, command string) error {
	_, _, err := b.client.moveWithProfile(ctx, profile, command, 0, 0.8, 0.5)
	return err
}

func (b *PresetBridge) request(ctx context.Context, profile, action, token, name string) (string, error) {
	values := []xmlPresetValue{{XMLName: xml.Name{Space: ptzWSDL, Local: "ProfileToken"}, Value: profile}}
	if name != "" {
		values = append(values, xmlPresetValue{XMLName: xml.Name{Space: ptzWSDL, Local: "PresetName"}, Value: name})
	}
	if token != "" {
		values = append(values, xmlPresetValue{XMLName: xml.Name{Space: ptzWSDL, Local: "PresetToken"}, Value: token})
	}
	body, err := xml.Marshal(struct {
		XMLName xml.Name
		Values  []xmlPresetValue
	}{XMLName: xml.Name{Space: ptzWSDL, Local: action}, Values: values})
	if err != nil {
		return "", err
	}
	return b.client.soap(ctx, "/onvif/ptz_service", string(body), ptzWSDL+"/"+action)
}

type xmlPresetValue struct {
	XMLName xml.Name
	Value   string `xml:",chardata"`
}

func (b *PresetBridge) Identity(profile string) string {
	return b.client.baseURL + "\x00" + profile
}

// WaitIdle uses PTZ status when the bridge reports it. Some bridges accept
// GotoPreset but omit MoveStatus; the caller still verifies image stability.
func (b *PresetBridge) WaitIdle(ctx context.Context, profile string) bool {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	moving := false
	for ctx.Err() == nil {
		raw, err := b.request(ctx, profile, "GetStatus", "", "")
		var response struct {
			PanTilt string `xml:"Body>GetStatusResponse>PTZStatus>MoveStatus>PanTilt"`
			Zoom    string `xml:"Body>GetStatusResponse>PTZStatus>MoveStatus>Zoom"`
		}
		if err != nil || xml.Unmarshal([]byte(raw), &response) != nil {
			return !moving && ctx.Err() == nil
		}
		if response.PanTilt != "MOVING" && response.Zoom != "MOVING" {
			return !moving || response.PanTilt == "IDLE"
		}
		moving = true
		select {
		case <-ctx.Done():
			return false
		case <-time.After(400 * time.Millisecond):
		}
	}
	return false
}
