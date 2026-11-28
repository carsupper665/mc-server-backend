package service

import (
	"strings"
	"testing"
)

func TestReadLatestLog(t *testing.T) {
	chineseTail := strings.Repeat("中文", 1365)
	for _, tt := range []struct {
		name string
		log  string
		want string
	}{
		{name: "short log", log: "中文", want: "中文"},
		{name: "exactly 8 KiB", log: chineseTail + "ab", want: chineseTail + "ab"},
		{name: "cut at character boundary", log: "前" + chineseTail + "ab", want: chineseTail + "ab"},
		{name: "cut inside a Chinese character", log: strings.Repeat("前", 270) + chineseTail, want: chineseTail},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := NewServer("sid", "oid", "", "", nil, Launch{})
			server.logBuffer.WriteString(tt.log)
			if got := server.ReadLatestLog(); got != tt.want {
				t.Errorf("got %d bytes starting with %q, want %d bytes starting with %q", len(got), got[:min(6, len(got))], len(tt.want), tt.want[:min(6, len(tt.want))])
			}
		})
	}
}
