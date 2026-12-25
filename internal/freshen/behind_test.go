package freshen_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/freshen"
)

func TestBehindNote(t *testing.T) {
	for _, tc := range []struct {
		err   error
		files int
		want  string
	}{
		{context.DeadlineExceeded, 3, "up to 3 file(s) behind. Do this."},
		{context.DeadlineExceeded, -1, "still being updated. Do this."},
		{errors.New("disk full"), 2, "up to 2 file(s) behind (disk full). Do this."},
		{errors.New("disk full"), -1, "could not check the files for changes (disk full). Do this."},
		{freshen.ErrIndexIncomplete, -1, "no `sense scan` has finished"},
	} {
		if got := freshen.BehindNote(tc.err, tc.files, "Do this."); !strings.Contains(got, tc.want) {
			t.Errorf("BehindNote(%v, %d) = %q, want %q", tc.err, tc.files, got, tc.want)
		}
	}
}
