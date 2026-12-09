package notify

import (
	"net/url"
	"strings"
)

// ConsoleOrigin accepts the origin of the SPA. External delivery must use the
// address configured by the operator, rather than a request host or media URL.
func ConsoleOrigin(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		(u.EscapedPath() != "" && u.EscapedPath() != "/") {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func (w *Worker) WithConsolePublicBase(raw string) *Worker {
	w.consolePublicBase = ConsoleOrigin(raw)
	return w
}

func (w *Worker) eventURL(id string) string {
	if w.consolePublicBase == "" || id == "" || id == "." || id == ".." {
		return ""
	}
	return w.consolePublicBase + "/events/" + url.PathEscape(id)
}
