package interceptor

import (
	"context"
	"testing"

	"google.golang.org/grpc/metadata"
)

// The change log stores the address as inet, so only the client's own address passes, never a proxy list.
func TestClientIP(t *testing.T) {
	for name, tc := range map[string]struct {
		md   metadata.MD
		want string
	}{
		"real ip":              {metadata.Pairs("x-real-ip", "10.0.0.1", "x-forwarded-for", "10.0.0.2"), "10.0.0.1"},
		"forwarded list":       {metadata.Pairs("x-forwarded-for", "10.0.0.2, 172.16.0.1"), "10.0.0.2"},
		"ipv6":                 {metadata.Pairs("x-real-ip", " 2001:db8::1 "), "2001:db8::1"},
		"bad real ip":          {metadata.Pairs("x-real-ip", "unknown", "x-forwarded-for", "10.0.0.2"), "10.0.0.2"},
		"nothing parses":       {metadata.Pairs("x-real-ip", "unknown"), ""},
		"no address forwarded": {metadata.MD{}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := clientIP(metadata.NewIncomingContext(context.Background(), tc.md)); got != tc.want {
				t.Errorf("clientIP = %q, want %q", got, tc.want)
			}
		})
	}

	if got := clientIP(context.Background()); got != "" {
		t.Errorf("clientIP without metadata = %q, want none", got)
	}
}
