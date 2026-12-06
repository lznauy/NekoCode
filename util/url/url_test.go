package url

import "testing"

func TestConfiguredProviderEndpoint(t *testing.T) {
	for _, tc := range []struct{ base, want string }{
		{"https://proxy.test/v1/messages/?tag=a/", "https://proxy.test/v1/messages?tag=a/"},
		{"https://proxy.test/team%2Facme", "https://proxy.test/team%2Facme/v1/messages"},
		{"https://proxy.test/team%2Fv1", "https://proxy.test/team%2Fv1/v1/messages"},
		{"https://proxy.test/team%2Fmessages", "https://proxy.test/team%2Fmessages/v1/messages"},
		{"https://proxy.test/%76%31", "https://proxy.test/%76%31/messages"},
	} {
		if got := JoinURLPathWithVersion(tc.base, "v1", "messages"); got != tc.want {
			t.Errorf("endpoint for %s = %s, want %s", tc.base, got, tc.want)
		}
	}
}
