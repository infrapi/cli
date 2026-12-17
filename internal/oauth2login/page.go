package oauth2login

import (
	_ "embed"
	"encoding/base64"
	"html/template"
	"net/http"
)

// The page the browser lands on at the end of a login, on the loopback
// listener: one template for success and failure, the logo inlined, nothing
// fetched from elsewhere.
var (
	//go:embed page.html.tmpl
	pageSource string
	//go:embed infrapi.png
	logoPNG []byte

	pageTemplate = template.Must(template.New("page").Parse(pageSource))
	// logoURL is built here, from the embedded file: template.URL tells
	// html/template it is safe as a URL.
	logoURL = template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(logoPNG)) //#nosec G203 -- our own embedded image
)

type page struct {
	OK      bool
	Server  string
	Message string
	Logo    template.URL
}

// writePage answers the browser: html/template escapes the server and the
// message, which come from the callback's query.
func writePage(w http.ResponseWriter, status int, p page) error {
	p.Logo = logoURL
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src data:; style-src 'unsafe-inline'")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	return pageTemplate.Execute(w, p)
}
