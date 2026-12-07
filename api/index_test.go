package handler

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestVercelPathRewrite(t *testing.T) {
	for path, want := range map[string]int{
		"/api/index?path=healthz":        200,
		"/api/index?path=":               200, // home page
		"/api/index?path=v1/records/xyz": 400,
		"/api/index?path=does-not-exist": 404,
	} {
		rec := httptest.NewRecorder()
		Handler(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != want {
			t.Errorf("%s: code %d, want %d", path, rec.Code, want)
		}
	}
	rec := httptest.NewRecorder()
	Handler(rec, httptest.NewRequest("POST", "/api/index?path=v1/hash", strings.NewReader("hello")))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "0x2cf24dba") {
		t.Errorf("hash: %d %s", rec.Code, rec.Body.String())
	}
}
