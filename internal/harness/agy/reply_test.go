package agy

import (
	"strings"
	"testing"
)

// agyStream is a turn's stream: agent_response steps' texts (with step indexes), a tool step
// between them, then a result whose response is response.
func agyStream(response string, steps map[int]string) []byte {
	var b strings.Builder
	b.WriteString(`{"event":"init","conversation_id":"c0ffee00-0000-4000-a000-000000000001","init":{"model":"gemini-test"}}` + "\n")
	for i := 0; i < 10; i++ {
		t, ok := steps[i]
		if !ok {
			continue
		}
		b.WriteString(`{"event":"step_update","step_update":{"step_index":` + itoa(i) + `,"state":"DONE","step_type":"agent_response","text_delta":` + quote(t) + `}}` + "\n")
	}
	b.WriteString(`{"event":"result","result":{"status":"SUCCESS","response":` + quote(response) + `}}` + "\n")
	return []byte(b.String())
}

func TestReplyIsTheLastResponse(t *testing.T) {
	interim := "Running the script now; it polls for up to 30 seconds. I'll report once it finishes.\n"
	final := "Done: 5 events ingested and 5 read back.\n"
	cases := []struct {
		name, response string
		steps          map[int]string
		want           string
		narrations     int
	}{
		// agy joins every agent response into the result's: the reply is the last one.
		{"joined", interim + final, map[int]string{1: interim, 3: final}, final, 2},
		{"joined, trailing space differs", interim + final + "\n", map[int]string{1: interim, 3: final}, final, 2},
		// A blank last response doesn't replace the reply.
		{"blank last", interim + final, map[int]string{1: interim, 3: final, 5: "\n"}, final, 2},
		// A response that doesn't end with the last text stays the reply.
		{"different", "A summary agy wrote itself.", map[int]string{1: interim, 3: final}, "A summary agy wrote itself.", 2},
		{"no steps", "PONG\n", nil, "PONG\n", 0},
		{"one step", "PONG\n", map[int]string{1: "PONG\n"}, "PONG\n", 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, err := parse(agyStream(c.response, c.steps))
			if err != nil {
				t.Fatal(err)
			}
			if res.Reply != c.want {
				t.Fatalf("reply %q, want %q", res.Reply, c.want)
			}
			// The whole transcript stays in Narrations.
			if len(res.Events.Narrations) != c.narrations {
				t.Fatalf("narrations %+v", res.Events.Narrations)
			}
		})
	}
}

func itoa(i int) string { return string(rune('0' + i)) }

func quote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return `"` + r.Replace(s) + `"`
}
