package middlewares

import "testing"

func TestPrivilegedRoutesRequireAdminScopes(t *testing.T) {
	for _, test := range []struct{ method, path string }{
		{"POST", "/api/v1/network/traces/create"},
		{"GET", "/api/v1/monitors/files/list"},
		{"GET", "/api/v1/monitors/files/download"},
		{"POST", "/api/v1/monitors/docker/:operation"},
		{"POST", "/api/v1/monitors/ssh/ticket"},
		{"POST", "/api/v1/monitors/update-agent"},
		{"POST", "/api/v1/monitors/reset-token"},
		{"POST", "/api/v1/monitors/delete"},
		{"GET", "/api/v1/proxy/website-traffic"},
		{"POST", "/api/v1/users/create"},
		{"POST", "/api/v1/users/edit"},
		{"DELETE", "/api/v1/users/delete"},
		{"POST", "/api/v1/ops/backup/full/restore"},
		{"PUT", "/api/v1/ops/backup/webdav/config"},
		{"POST", "/api/v1/ops/backup/webdav/run"},
		{"POST", "/api/v1/ops/backup/webdav/restore"},
		{"POST", "/api/v1/tasks/retry"},
		{"POST", "/api/v1/tasks/cancel"},
		{"POST", "/api/v1/probes/push-config"},
	} {
		if got := requiredScope(test.method, test.path); got != "admin" {
			t.Errorf("%s %s got %s", test.method, test.path, got)
		}
	}
	if got := requiredScope("GET", "/api/v1/monitors/list"); got != "read" {
		t.Fatal("monitor metrics read unnecessarily privileged")
	}
	if got := requiredScope("POST", "/api/v1/future-operation"); got != "" {
		t.Fatal("unclassified route must deny API tokens")
	}
	if publicOrDeviceRoute("POST", "/api/v1/auth/login-other") {
		t.Fatal("lookalike must not inherit public access")
	}
}
