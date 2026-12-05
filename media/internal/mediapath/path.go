package mediapath

import (
	"path"
	"regexp"
	"strings"
)

var streamIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func ValidStreamID(id string) bool {
	return streamIDPattern.MatchString(id)
}

// Valid restricts signed downloads to media trees, excluding the database,
// Xiaomi credentials and go2rtc configuration in the same data directory.
func Valid(key string) bool {
	if key == "" || strings.ContainsAny(key, "\\\x00") || path.IsAbs(key) || path.Clean(key) != key {
		return false
	}
	for _, prefix := range []string{"segments/", "snapshots/", "clips/", "images/", "basemaps/", "videos/"} {
		if strings.HasPrefix(key, prefix) {
			switch strings.ToLower(path.Ext(key)) {
			case ".jpg", ".jpeg", ".png", ".mp4":
				return true
			}
		}
	}
	return false
}
