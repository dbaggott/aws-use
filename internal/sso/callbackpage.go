package sso

import (
	_ "embed"
	"html/template"
	"net/http"
)

//go:embed callback.html
var callbackHTML string

var callbackTemplate = template.Must(template.New("callback").Parse(callbackHTML))

// callbackPage is what the browser shows when a sign-in ends: that it signed in
// to Session or, when Problem is set, what went wrong and what to do Next.
type callbackPage struct {
	Session string
	Problem string
	Next    string
}

func (p callbackPage) write(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// The page is self-contained, so nothing on it may load or run.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:")
	if p.Problem != "" {
		w.WriteHeader(http.StatusBadRequest)
	}
	_ = callbackTemplate.Execute(w, p)
}
