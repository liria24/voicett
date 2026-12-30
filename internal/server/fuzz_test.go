package server

import (
	"net/http"
	"testing"
)

func FuzzAcceptsGzip(f *testing.F) {
	f.Add("")
	f.Add("gzip")
	f.Add("gzip;q=0")
	f.Add("br, gzip;q=0.8, *;q=0.1")
	f.Add("*;q=0.5, gzip;q=0.000")
	f.Add("gzip;q=invalid, deflate")
	f.Fuzz(func(_ *testing.T, headerVal string) {
		req, _ := http.NewRequest(http.MethodGet, "http://localhost/v1/admin/overview", nil)
		req.Header.Set("Accept-Encoding", headerVal)
		_ = acceptsGzip(req)
	})
}
