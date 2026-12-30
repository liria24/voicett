package server

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestAcceptsGzipQualityParsing(t *testing.T) {
	t.Parallel()
	cases := []struct {
		header string
		want   bool
	}{
		{"", false},
		{"identity", false},
		{"gzip", true},
		{"deflate, gzip, br", true},
		{"gzip;q=1.0", true},
		{"gzip;q=0.5", true},
		{"gzip; q=0.01", true},
		{"gzip;foo=0", true},
		{"gzip;q=0", false},
		{"gzip;q=0.0", false},
		{"gzip;q=0.000", false},
		{"gzip; q = 0.000", false},
		{"gzip;q=0;ext=0.1", false},
		{"gzip;foo=1;q=0.0", false},
		{"gzip;q=-0.5", false},
		{"gzip;q=invalid", false},
		{"br, gzip;q=0.0", false},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/v1/admin/overview", nil)
		if tc.header != "" {
			req.Header.Set("Accept-Encoding", tc.header)
		}
		if got := acceptsGzip(req); got != tc.want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", tc.header, got, tc.want)
		}
	}
}

func TestAdminGzipETagSingleflightAndFeedbackInvalidation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		srv := NewServer(Config{
			OIDCVerifier: stubVerifier{validToken: "oidc-jwt"},
		}, nil, nil)

		var overviewCalls atomic.Int32
		var feedbackCalls atomic.Int32
		firstEntered := make(chan struct{})
		releaseFirst := make(chan struct{})
		var enteredOnce sync.Once
		srv.SetHandlers(Handlers{
			AdminOverview: func(_ context.Context) (any, error) {
				if overviewCalls.Add(1) == 1 {
					enteredOnce.Do(func() { close(firstEntered) })
					<-releaseFirst
				}
				return map[string]any{
					"status":  "ok",
					"padding": strings.Repeat("voicett-overview-", 64),
				}, nil
			},
			AdminFeedbackList: func(_ context.Context, status string, limit int) (any, error) {
				n := feedbackCalls.Add(1)
				return map[string]any{
					"status": status,
					"limit":  limit,
					"rev":    n,
				}, nil
			},
			AdminFeedbackUpdate: func(_ context.Context, id int64, status string) (any, error) {
				return map[string]any{"id": id, "status": status}, nil
			},
		})

		const workers = 6
		var wg sync.WaitGroup
		etags := make([]string, workers)
		for i := range workers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				req := httptest.NewRequest(http.MethodGet, "/v1/admin/overview", nil)
				req.Header.Set("Authorization", "Bearer oidc-jwt")
				req.Header.Set("Accept-Encoding", "gzip")
				rec := httptest.NewRecorder()
				srv.Handler().ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Errorf("worker %d: expected 200, got %d", idx, rec.Code)
					return
				}
				if rec.Header().Get("Content-Encoding") != "gzip" {
					t.Errorf("worker %d: expected Content-Encoding=gzip, got %q", idx, rec.Header().Get("Content-Encoding"))
				}
				if !strings.Contains(rec.Header().Get("Vary"), "Accept-Encoding") {
					t.Errorf("worker %d: expected Vary to contain Accept-Encoding, got %q", idx, rec.Header().Get("Vary"))
				}
				gr, err := gzip.NewReader(rec.Body)
				if err != nil {
					t.Errorf("worker %d: gzip reader: %v", idx, err)
					return
				}
				raw, err := io.ReadAll(gr)
				_ = gr.Close()
				if err != nil {
					t.Errorf("worker %d: gunzip: %v", idx, err)
					return
				}
				var decoded map[string]any
				if err := json.Unmarshal(raw, &decoded); err != nil || decoded["status"] != "ok" {
					t.Errorf("worker %d: unexpected decoded payload: %v %s", idx, err, string(raw))
				}
				etags[idx] = rec.Header().Get("ETag")
			}(i)
		}
		<-firstEntered
		synctest.Wait()
		close(releaseFirst)
		wg.Wait()

		if overviewCalls.Load() != 1 {
			t.Fatalf("expected singleflight + cache to invoke provider once, got %d", overviewCalls.Load())
		}
		etag := etags[0]
		if etag == "" || !strings.HasPrefix(etag, `W/"`) {
			t.Fatalf("expected weak ETag, got %q", etag)
		}

		req304 := httptest.NewRequest(http.MethodGet, "/v1/admin/overview", nil)
		req304.Header.Set("Authorization", "Bearer oidc-jwt")
		req304.Header.Set("If-None-Match", etag)
		rec304 := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec304, req304)
		if rec304.Code != http.StatusNotModified {
			t.Fatalf("expected 304 Not Modified, got %d", rec304.Code)
		}
		if rec304.Body.Len() != 0 {
			t.Fatalf("expected empty body on 304, got %d bytes", rec304.Body.Len())
		}

		getFeedback := func() int {
			rec := doTestReq(srv, http.MethodGet, "/v1/admin/feedback?status=open&limit=25", "oidc-jwt", "")
			if rec.Code != http.StatusOK {
				t.Fatalf("GET feedback: expected 200, got %d", rec.Code)
			}
			var out struct {
				Rev int `json:"rev"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatalf("unmarshal feedback: %v", err)
			}
			return out.Rev
		}

		if rev1 := getFeedback(); rev1 != 1 {
			t.Fatalf("expected rev=1 on initial feedback GET, got %d", rev1)
		}
		if revCached := getFeedback(); revCached != 1 {
			t.Fatalf("expected cached rev=1 on repeat feedback GET, got %d", revCached)
		}
		if rec := doTestReq(srv, http.MethodPatch, "/v1/admin/feedback/9", "oidc-jwt", `{"status":"resolved"}`); rec.Code != http.StatusOK {
			t.Fatalf("PATCH feedback: expected 200, got %d", rec.Code)
		}
		if revAfterPatch := getFeedback(); revAfterPatch != 2 {
			t.Fatalf("expected rev=2 after PATCH cache invalidation, got %d", revAfterPatch)
		}
	})
}

func TestAdminFeedbackInvalidationPreventsStaleWriteBack(t *testing.T) {
	t.Parallel()
	srv := NewServer(Config{
		OIDCVerifier: stubVerifier{validToken: "oidc-jwt"},
	}, nil, nil)

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var calls atomic.Int32

	srv.SetHandlers(Handlers{
		AdminFeedbackList: func(_ context.Context, status string, limit int) (any, error) {
			n := calls.Add(1)
			if n == 1 {
				close(firstStarted)
				<-releaseFirst
				return map[string]any{"status": status, "limit": limit, "rev": 1}, nil
			}
			return map[string]any{"status": status, "limit": limit, "rev": 2}, nil
		},
		AdminFeedbackUpdate: func(_ context.Context, id int64, status string) (any, error) {
			return map[string]any{"id": id, "status": status}, nil
		},
	})

	get1Done := make(chan int, 1)
	go func() {
		rec := doTestReq(srv, http.MethodGet, "/v1/admin/feedback?status=open&limit=25", "oidc-jwt", "")
		var out struct {
			Rev int `json:"rev"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		get1Done <- out.Rev
	}()

	<-firstStarted

	if rec := doTestReq(srv, http.MethodPatch, "/v1/admin/feedback/1", "oidc-jwt", `{"status":"resolved"}`); rec.Code != http.StatusOK {
		t.Fatalf("PATCH feedback failed: code=%d", rec.Code)
	}

	close(releaseFirst)
	if rev1 := <-get1Done; rev1 != 1 {
		t.Fatalf("expected in-flight GET #1 to receive rev=1, got %d", rev1)
	}

	rec2 := doTestReq(srv, http.MethodGet, "/v1/admin/feedback?status=open&limit=25", "oidc-jwt", "")
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET #2 failed: code=%d", rec2.Code)
	}
	var out2 struct {
		Rev int `json:"rev"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &out2); err != nil {
		t.Fatalf("unmarshal GET #2: %v", err)
	}
	if out2.Rev != 2 {
		t.Fatalf("expected rev=2 after PATCH invalidation (no stale write-back), got %d", out2.Rev)
	}
}

func TestServeCachedAdminJSONRespectsClientCancel(t *testing.T) {
	t.Parallel()
	srv := NewServer(Config{
		OIDCVerifier: stubVerifier{validToken: "oidc-jwt"},
	}, nil, nil)

	providerStarted := make(chan struct{})
	releaseProvider := make(chan struct{})
	srv.SetHandlers(Handlers{
		AdminOverview: func(_ context.Context) (any, error) {
			close(providerStarted)
			<-releaseProvider
			return map[string]any{"status": "ok"}, nil
		},
	})

	ctx1, cancel1 := context.WithCancel(context.Background())
	req1 := httptest.NewRequest(http.MethodGet, "/v1/admin/overview", nil).WithContext(ctx1)
	req1.Header.Set("Authorization", "Bearer oidc-jwt")
	done1 := make(chan struct{})
	go func() {
		defer close(done1)
		srv.Handler().ServeHTTP(httptest.NewRecorder(), req1)
	}()

	<-providerStarted

	var rec2 *httptest.ResponseRecorder
	done2 := make(chan struct{})
	go func() {
		defer close(done2)
		rec2 = doTestReq(srv, http.MethodGet, "/v1/admin/overview", "oidc-jwt", "")
	}()

	cancel1()
	select {
	case <-done1:
	case <-time.After(2 * time.Second):
		close(releaseProvider)
		t.Fatal("expected canceled client handler to return immediately via DoChan")
	}

	close(releaseProvider)
	select {
	case <-done2:
	case <-time.After(time.Second):
		t.Fatal("expected non-canceled request 2 to finish after provider released")
	}
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected request 2 status 200, got %d", rec2.Code)
	}
}

func TestAdminSnapCacheInvalidationAndNoCacheBypass(t *testing.T) {
	t.Parallel()
	var listCalls atomic.Int32
	srv := NewServer(Config{
		OIDCVerifier: stubVerifier{validToken: "oidc-tok"},
	}, nil, nil)
	srv.SetHandlers(Handlers{
		AdminChangelogList: func(_ context.Context, _ string, _ int) (any, error) {
			n := listCalls.Add(1)
			return map[string]any{"call": n}, nil
		},
	})

	getCallNum := func(cacheControl string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/admin/changelog?status=published&limit=100", nil)
		req.Header.Set("Authorization", "Bearer oidc-tok")
		if cacheControl != "" {
			req.Header.Set("Cache-Control", cacheControl)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET changelog status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out struct {
			Call int `json:"call"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		return out.Call
	}

	if got := getCallNum(""); got != 1 {
		t.Fatalf("expected first call=1, got %d", got)
	}
	if got := getCallNum(""); got != 1 {
		t.Fatalf("expected cached call=1, got %d", got)
	}
	if got := getCallNum("no-cache"); got != 2 {
		t.Fatalf("expected no-cache bypass call=2, got %d", got)
	}
	srv.InvalidateAdminCache("changelog:")
	if got := getCallNum(""); got != 3 {
		t.Fatalf("expected post-invalidation call=3, got %d", got)
	}
}
