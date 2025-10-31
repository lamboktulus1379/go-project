package oauthinfra

import (
	dom "my-project/domain/oauth"
	"testing"
)

func TestGoogleAdapter_MapScopesToCapabilities(t *testing.T) {
	g := NewGoogleAdapter()
	cases := []struct {
		name       string
		scopes     []string
		expectCaps []dom.Capability
	}{
		{"openid only", []string{"openid"}, []dom.Capability{dom.CapabilityProfileBasic}},
		{"email only", []string{"email"}, []dom.Capability{dom.CapabilityProfileBasic}},
		{"profile only", []string{"profile"}, []dom.Capability{dom.CapabilityProfileBasic}},
		{"youtube readonly", []string{"https://www.googleapis.com/auth/youtube.readonly"}, []dom.Capability{dom.CapabilityYouTubeRead}},
		{"youtube upload", []string{"https://www.googleapis.com/auth/youtube.upload"}, []dom.Capability{dom.CapabilityYouTubeUpload}},
		{"youtube manage", []string{"https://www.googleapis.com/auth/youtube"}, []dom.Capability{dom.CapabilityYouTubeManage}},
		{"youtube secure", []string{"https://www.googleapis.com/auth/youtube.force-ssl"}, []dom.Capability{dom.CapabilityYouTubeSecure}},
		{"mixed duplicates", []string{"openid", "email", "profile", "email"}, []dom.Capability{dom.CapabilityProfileBasic}},
		{"irrelevant scope", []string{"custom.scope"}, []dom.Capability{}},
		{"mixed relevant + irrelevant", []string{"custom.scope", "profile", "https://www.googleapis.com/auth/youtube.readonly"}, []dom.Capability{dom.CapabilityProfileBasic, dom.CapabilityYouTubeRead}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			caps := g.MapScopesToCapabilities(c.scopes)
			// convert to map for comparison
			got := map[dom.Capability]struct{}{}
			for _, cp := range caps {
				got[cp] = struct{}{}
			}
			exp := map[dom.Capability]struct{}{}
			for _, cp := range c.expectCaps {
				exp[cp] = struct{}{}
			}
			if len(got) != len(exp) {
				t.Fatalf("expected %d caps, got %d (%v)", len(exp), len(got), caps)
			}
			for ec := range exp {
				if _, ok := got[ec]; !ok {
					t.Fatalf("missing capability %s (caps=%v)", ec, caps)
				}
			}
		})
	}
}

func TestScopeFromCapabilities(t *testing.T) {
	// We rely on function being in same package to test directly
	out := scopeFromCapabilities([]dom.Capability{dom.CapabilityProfileBasic})
	// Should include openid, email, profile (order not guaranteed)
	required := map[string]struct{}{"openid": {}, "email": {}, "profile": {}}
	found := map[string]struct{}{}
	for _, s := range out {
		found[s] = struct{}{}
	}
	for r := range required {
		if _, ok := found[r]; !ok {
			t.Fatalf("expected scope %s in output: %v", r, out)
		}
	}
}

func TestScopeFromCapabilities_YouTube(t *testing.T) {
	out := scopeFromCapabilities([]dom.Capability{dom.CapabilityYouTubeRead, dom.CapabilityYouTubeUpload})
	// Expect the two YouTube scopes (order not guaranteed)
	required := map[string]struct{}{
		"https://www.googleapis.com/auth/youtube.readonly": {},
		"https://www.googleapis.com/auth/youtube.upload":   {},
	}
	found := map[string]struct{}{}
	for _, s := range out {
		found[s] = struct{}{}
	}
	for r := range required {
		if _, ok := found[r]; !ok {
			t.Fatalf("expected scope %s; got %v", r, out)
		}
	}
}
