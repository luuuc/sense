package freshen

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// AnswerLimit is how long a query waits for an up-to-date index. After it, the
// query answers from the index as it is, and says so with BehindNote.
const AnswerLimit = 10 * time.Second

// BehindNote is the line that goes with an answer from an index that may be
// behind the tree. err is what kept the index from catching up, files what
// Behind returned, and advice says what to do about it.
func BehindNote(err error, files int, advice string) string {
	if errors.Is(err, ErrIndexIncomplete) {
		return "Note: this answer may be incomplete: no `sense scan` has finished on this index. Ask again once one has."
	}
	why := "Sense could not check the files for changes"
	late := errors.Is(err, context.DeadlineExceeded)
	switch {
	case files > 0:
		why = fmt.Sprintf("the index may be up to %d file(s) behind", files)
	case late:
		why = "the index is still being updated"
	}
	if !late {
		why += fmt.Sprintf(" (%v)", err)
	}
	return "Note: this answer may be out of date: " + why + ". " + advice
}
