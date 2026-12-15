package api

import (
	"strings"
	"testing"

	"github.com/PRLabsInc/yass/internal/protocol"
)

func TestPlaybackParseFilesCountsBeyondTheList(t *testing.T) {
	zero := strings.Repeat("0", 40)
	one := strings.Repeat("1", 40)
	section := "total 7\x00" +
		":000000 100644 " + zero + " " + one + " A\x00total 5\x00" +
		":100644 100644 " + one + " " + zero + " M\x00b.go\x00" +
		"3\t0\ttotal 5\x00" + "2\t1\tb.go\x00"
	files, omitted := playbackParseFiles(section, 500)
	if len(files) != 2 || omitted != 5 {
		t.Fatalf("files = %d, omitted = %d", len(files), omitted)
	}
	if files[0].Path != "total 5" || files[0].Status != protocol.PlaybackFileAdded || files[0].Added != 3 {
		t.Fatalf("first = %+v", files[0])
	}
	if files[1].Path != "b.go" || files[1].Added != 2 || files[1].Removed != 1 {
		t.Fatalf("second = %+v", files[1])
	}
	files, omitted = playbackParseFiles(section, 1)
	if len(files) != 1 || omitted != 6 {
		t.Fatalf("capped files = %d, omitted = %d", len(files), omitted)
	}
	files, omitted = playbackParseFiles("", 10)
	if len(files) != 0 || omitted != 0 {
		t.Fatalf("empty files = %d, omitted = %d", len(files), omitted)
	}
}
