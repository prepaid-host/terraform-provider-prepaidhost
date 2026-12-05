// Copyright (c) Prepaid-Host
// SPDX-License-Identifier: MPL-2.0

package client_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/prepaid-host/terraform-provider-prepaidhost/internal/client"
)

// The root server firewall endpoints answer errors as
// {"success":false,"message":"..."} — no error object, no result.
func TestDoRaw_TopLevelMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"success":false,"message":"Server not found."}`)
	}))
	t.Cleanup(srv.Close)

	err := client.New(srv.URL, "t", fastRetries).DoRaw(context.Background(), http.MethodGet, "/rootserver/1/firewall", nil, nil)
	apiErr, ok := client.AsAPIError(err)
	if !ok {
		t.Fatalf("err = %v, want *APIError", err)
	}
	if apiErr.Message != "Server not found." {
		t.Errorf("Message = %q, want the top-level message", apiErr.Message)
	}
	if !client.IsNotFound(err) {
		t.Errorf("IsNotFound = false, want true for an enveloped 404")
	}
}

// A write is repeated after 429 only when the caller allows it.
func TestAllowThrottleRetry(t *testing.T) {
	for name, tc := range map[string]struct {
		allow     bool
		wantCalls int32
		wantErr   bool
	}{
		"not allowed": {false, 1, true},
		"allowed":     {true, 2, false},
	} {
		t.Run(name, func(t *testing.T) {
			srv, calls := throttlingServer(t, 1, "0")
			ctx := context.Background()
			if tc.allow {
				ctx = client.AllowThrottleRetry(ctx)
			}
			err := client.New(srv.URL, "t", fastRetries).Do(ctx, http.MethodPut, "/rootserver/1/rdns", map[string]string{"address": "203.0.113.1"}, nil, nil)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if calls.Load() != tc.wantCalls {
				t.Errorf("calls = %d, want %d", calls.Load(), tc.wantCalls)
			}
		})
	}
}
