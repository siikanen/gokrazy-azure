package imds

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUserData(t *testing.T) {
	for _, tc := range []struct {
		status     int
		body, want string
		wantErr    string
	}{
		{200, `{"name":"vm","userData":"eyJhIjoxfQ=="}`, `{"a":1}`, ""},
		{200, `{"name":"vm","userData":""}`, "", ""},
		{200, `{"name":"vm"}`, "", ""},
		{500, `oops`, "", "500"},
		{200, `{"userData":"***"}`, "", "imds user data"},
		{200, `not json`, "", "imds user data"},
	} {
		t.Run(tc.body, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			got, err := UserData(context.Background(), srv.URL, nil)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want one containing %q", err, tc.wantErr)
				}
				if !strings.HasPrefix(err.Error(), "imds user data: ") {
					t.Errorf("err = %q, want prefix %q", err, "imds user data: ")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var want []byte
			if tc.want != "" {
				want = []byte(tc.want)
			}
			if (got == nil) != (want == nil) || !bytes.Equal(got, want) {
				t.Errorf("UserData = %q (nil %v), want %q (nil %v)", got, got == nil, want, want == nil)
			}
		})
	}
}

func TestUserDataRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/metadata/instance/compute" ||
			q.Get("api-version") != "2021-01-01" || q.Get("format") != "json" ||
			r.Header.Get("Metadata") != "true" {
			t.Errorf("bad request: %s %s, Metadata %q", r.Method, r.URL, r.Header.Get("Metadata"))
		}
		io.WriteString(w, `{"userData":"aGk="}`)
	}))
	defer srv.Close()
	got, err := UserData(context.Background(), srv.URL, srv.Client())
	if err != nil || string(got) != "hi" {
		t.Fatalf("UserData = %q, %v", got, err)
	}
}

func TestOnAzure(t *testing.T) {
	for _, tc := range []struct {
		name, tag string
		want      bool
	}{
		{"azure", azureAssetTag + "\n", true},
		{"qemu", "\n", false},
		{"other", "Default string\n", false},
		{"absent", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if tc.tag != "" {
				d := filepath.Join(root, "sys/class/dmi/id")
				os.MkdirAll(d, 0o755)
				os.WriteFile(filepath.Join(d, "chassis_asset_tag"), []byte(tc.tag), 0o644)
			}
			if got := OnAzure(root); got != tc.want {
				t.Errorf("OnAzure = %v, want %v", got, tc.want)
			}
		})
	}
}
