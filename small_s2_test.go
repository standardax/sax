package sax

import (
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
)

// A number float64 can't hold exactly (an identifier of 2^53 or more) mentions nothing: never the
// neighbor it was rounded to. One it holds exactly mentions as its text.
func TestMentionOfLargeNumbers(t *testing.T) {
	var big any = float64(9007199254740993) // read from a body: rounded to ...992
	if mentionOf(big).Match("the order is 9007199254740992") || mentionOf(big).Match("the order is 9007199254740993") {
		t.Error("a rounded identifier mentioned")
	}
	if !mentionOf(float64(123456789)).Match("order 123456789 shipped") {
		t.Error("an exact identifier didn't mention")
	}
}

// A request made after the conversation's last turn ended (a process the agent left running) takes
// that turn's name, but isn't the agent's try under an exercise prompt.
func TestAfterTheLastTurnIsNotTheTry(t *testing.T) {
	r := &Record{r: &rec.Record{Turns: []rec.Turn{{Name: "start", End: 50 * time.Second}, {Name: turnExercise, Start: 60 * time.Second, End: 100 * time.Second}}}}
	for _, tc := range []struct {
		at   time.Duration
		want bool
	}{
		{90 * time.Second, true},
		{101 * time.Second, true}, // within the clocks' skew
		{130 * time.Second, false},
	} {
		if got := r.promptTurnOf(turnExercise, tc.at); got != tc.want {
			t.Errorf("at %s: %v, want %v", tc.at, got, tc.want)
		}
	}
}
