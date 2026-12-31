package ecs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"pricing-catalog/pkg/catalog"
	"pricing-catalog/pkg/connector"
	"pricing-catalog/pkg/connector/testkit"
)

const fixturePath = "testdata/ecs.json"

// The fixture holds 14 in-scope rows and one EVS row. Each row gives one
// pay-per-use record plus one record per offered reserved package:
// 9 rows with four packages, 3 with six, 2 with four (s2, s7n).
const wantRecords = 14 + 9*4 + 3*6 + 2*4

func readFixture(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	return data
}

func fixtureRecords(t *testing.T) []catalog.PricingRecord {
	t.Helper()
	records, err := New(WithReader(bytes.NewReader(readFixture(t)))).Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	return records
}

func TestConnectorContract(t *testing.T) {
	data := readFixture(t)
	records := testkit.AssertConnectorContract(t, func() connector.Connector {
		return New(WithReader(bytes.NewReader(data)))
	})
	if len(records) != wantRecords {
		t.Fatalf("len(records) = %d, want %d", len(records), wantRecords)
	}
	if err := catalog.ValidateRecords(records); err != nil {
		t.Fatalf("ValidateRecords: %v", err)
	}
}

func TestName(t *testing.T) {
	if got := New().Name(); got != "otc-ecs" {
		t.Fatalf("Name() = %q", got)
	}
}

// pagedServer serves the fixture's rows in pages the way the live API does,
// honouring limitFrom and limitMax.
func pagedServer(t *testing.T, size int, mutate func(page int, env map[string]any)) (*httptest.Server, *int32) {
	t.Helper()
	var env struct {
		Response struct {
			Result map[string][]json.RawMessage `json:"result"`
		} `json:"response"`
	}
	if err := json.Unmarshal(readFixture(t), &env); err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	rows := env.Response.Result["ecs"]
	var calls int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := int(atomic.AddInt32(&calls, 1))
		q := r.URL.Query()
		if q.Get("serviceName") != "ecs" || q.Get("limitMax") != "500" {
			t.Errorf("unexpected query %q", r.URL.RawQuery)
		}
		from, err := strconv.Atoi(q.Get("limitFrom"))
		if err != nil {
			t.Errorf("limitFrom: %v", err)
		}
		end := from + size
		if end > len(rows) {
			end = len(rows)
		}
		if from > len(rows) {
			from = len(rows)
		}
		body := map[string]any{
			"response": map[string]any{
				"httpCode": 200,
				"stats":    map[string]any{"count": len(rows), "recordsCount": end - from},
				"result":   map[string]any{"ecs": rows[from:end]},
			},
		}
		if mutate != nil {
			mutate(page, body["response"].(map[string]any))
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("encode: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestFetchPagesThroughAPI(t *testing.T) {
	srv, calls := pagedServer(t, 4, nil)

	records, err := New(WithHTTPClient(srv.Client()), WithBaseURL(srv.URL+"/api/")).Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if got := atomic.LoadInt32(calls); got != 4 {
		t.Fatalf("calls = %d, want 4 pages of 4 for 15 rows", got)
	}
	want := fixtureRecords(t)
	if len(records) != len(want) {
		t.Fatalf("len = %d, want %d", len(records), len(want))
	}
	for i := range records {
		if catalog.RecordKey(records[i]) != catalog.RecordKey(want[i]) || records[i].Price != want[i].Price {
			t.Fatalf("record %d differs from the single-page result", i)
		}
	}
	if u := records[0].Source.URL; u != srv.URL+"/api/?serviceName=ecs" {
		t.Fatalf("source url = %q", u)
	}
}

func TestFetchRejectsShortPage(t *testing.T) {
	srv, _ := pagedServer(t, 4, func(page int, resp map[string]any) {
		if page == 2 {
			resp["result"] = map[string]any{"ecs": []any{}}
		}
	})
	_, err := New(WithHTTPClient(srv.Client()), WithBaseURL(srv.URL)).Fetch(context.Background())
	if !errors.Is(err, errShortPage) {
		t.Fatalf("err = %v, want errShortPage", err)
	}
}

func TestFetchRejectsCountDrift(t *testing.T) {
	srv, _ := pagedServer(t, 4, func(page int, resp map[string]any) {
		if page == 2 {
			resp["stats"] = map[string]any{"count": 99}
		}
	})
	_, err := New(WithHTTPClient(srv.Client()), WithBaseURL(srv.URL)).Fetch(context.Background())
	if !errors.Is(err, errCountDrift) {
		t.Fatalf("err = %v, want errCountDrift", err)
	}
}

func TestFetchRejectsAPIErrorCode(t *testing.T) {
	srv, _ := pagedServer(t, 500, func(_ int, resp map[string]any) {
		resp["httpCode"] = 400
		resp["message"] = "bad"
	})
	_, err := New(WithHTTPClient(srv.Client()), WithBaseURL(srv.URL)).Fetch(context.Background())
	if err == nil || !strings.Contains(err.Error(), "httpCode 400") {
		t.Fatalf("err = %v", err)
	}
}

func TestFetchHTTPStatusError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "nope", http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	_, err := New(WithHTTPClient(srv.Client()), WithBaseURL(srv.URL)).Fetch(context.Background())
	var se *connector.SourceError
	if !errors.As(err, &se) || !strings.Contains(err.Error(), "503") {
		t.Fatalf("err = %v, want SourceError with 503", err)
	}
}

func TestFetchNetworkError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()

	if _, err := New(WithBaseURL(url)).Fetch(context.Background()); err == nil {
		t.Fatal("want error for closed server")
	}
}

func TestFetchMalformedJSON(t *testing.T) {
	_, err := New(WithReader(strings.NewReader("{not json"))).Fetch(context.Background())
	if err == nil || !strings.Contains(err.Error(), "decode response") {
		t.Fatalf("err = %v", err)
	}
}

func TestFetchEmptyResult(t *testing.T) {
	body := `{"response":{"httpCode":200,"stats":{"count":0},"result":[]}}`
	_, err := New(WithReader(strings.NewReader(body))).Fetch(context.Background())
	if !errors.Is(err, errNoServiceResult) {
		t.Fatalf("err = %v, want errNoServiceResult", err)
	}
}

func TestFetchRejectsPartialCapture(t *testing.T) {
	var env map[string]any
	if err := json.Unmarshal(readFixture(t), &env); err != nil {
		t.Fatal(err)
	}
	env["response"].(map[string]any)["stats"].(map[string]any)["count"] = 690
	data, _ := json.Marshal(env)

	_, err := New(WithReader(bytes.NewReader(data))).Fetch(context.Background())
	if err == nil || !strings.Contains(err.Error(), "must not be paged") {
		t.Fatalf("err = %v", err)
	}
}

func TestFetchCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := New(WithReader(bytes.NewReader(readFixture(t)))).Fetch(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
