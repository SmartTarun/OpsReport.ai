package server

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
)

// Users never see this server's own folders: clone URLs of built-in
// repositories and tool errors carry paths such as C:\Users\...\repos\x.git
// or /data/repos/x.git. They are replaced with a placeholder.
const hiddenPath = "[server path]"

var (
	// In plain text.
	winPathRE  = regexp.MustCompile(`(^|[^\w])[A-Za-z]:(?:\\|/[^/])[^\s"'<>]*`)
	unixPathRE = regexp.MustCompile(`(^|[^\w.:/-])/(?:data|home|tmp|var|Users|root|srv|opt|mnt|private)/[^\s"'<>]*`)
	// Inside JSON strings: a backslash only ever appears escaped (\\), so
	// the match never swallows the escape of a closing quote.
	winPathJSON  = regexp.MustCompile(`(^|[^\w])[A-Za-z]:(?:\\\\|/[^/"\s\\])(?:[^"\s\\]|\\\\)*`)
	unixPathJSON = regexp.MustCompile(`(^|[^\w.:/-])/(?:data|home|tmp|var|Users|root|srv|opt|mnt|private)/(?:[^"\s\\]|\\\\)*`)
)

// hidePaths removes server paths from a message.
func hidePaths(s string) string {
	s = winPathRE.ReplaceAllString(s, "${1}"+hiddenPath)
	return unixPathRE.ReplaceAllString(s, "${1}"+hiddenPath)
}

// userMessage turns an internal error text into one for people: the
// package prefix ("gitserver: ") goes, and so do server paths.
func userMessage(msg string) string {
	for _, p := range []string{"engagements: invalid: ", "pipelinefile: invalid: ", "codeagent: invalid request: "} {
		msg = strings.ReplaceAll(msg, p, "")
	}
	for _, p := range []string{"gitserver: ", "graph: ", "engagements: ", "lifecycle: ", "pipeline: ", "codeagent: ", "assistant: ", "approval: ", "pipelinefile: "} {
		msg = strings.ReplaceAll(msg, p, "")
	}
	msg = hidePaths(msg)
	if msg != "" {
		msg = strings.ToUpper(msg[:1]) + msg[1:]
	}
	return msg
}

// writeRedacted writes v as JSON with server paths removed. It is for
// release, run and deployment records, never for file contents.
func writeRedacted(w http.ResponseWriter, code int, v any) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("could not encode the response"))
		return
	}
	b = winPathJSON.ReplaceAll(b, []byte("${1}"+hiddenPath))
	b = unixPathJSON.ReplaceAll(b, []byte("${1}"+hiddenPath))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(append(b, '\n'))
}
