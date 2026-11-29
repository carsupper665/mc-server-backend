package service

import (
	"errors"
	"testing"
)

func TestRequireNewerRelease(t *testing.T) {
	tests := []struct {
		name, online, local string
		want                error
	}{
		{"higher revision", "v1.1.2-beta-1.3r11", "v1.1.2-beta-1.3r3", nil},
		{"higher beta minor", "v1.1.2-beta-1.4r3", "v1.1.2-beta-1.3r11", nil},
		{"local is newer", "v1.1.2-beta-1.3r11", "v1.1.2-beta-1.4r3", ErrAlreadyLatest},
		{"higher patch", "v1.1.2-beta-1.3r11", "V1.1.0-beta-2.3r12", nil},
		{"higher beta major", "V1.1.0-beta-2.3r12", "v1.1.0-beta-1.8r99", nil},
		{"release above beta", "v1.1.0", "V1.1.0-beta-2.3r12", nil},
		{"beta below release", "V1.1.0-beta-2.3r12", "v1.1.0", ErrAlreadyLatest},
		{"missing revision", "v0.1.0-beta-1.2", "V0.0.1", nil},
		{"case and revision zero", "V0.1.0-beta-1.2", "v0.1.0-beta-1.2r0", ErrAlreadyLatest},
		{"numeric core", "v1.10.0", "v1.9.0", nil},
		{"unknown tag", "latest", "v1.1.0", errInvalidUpdateVersion},
		{"malformed beta", "v1.1.0-beta-1.2r", "v1.0.0", errInvalidUpdateVersion},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := requireNewerRelease(tt.online, tt.local); !errors.Is(err, tt.want) {
				t.Fatalf("online %s, local %s: got %v, want %v", tt.online, tt.local, err, tt.want)
			}
		})
	}
}
