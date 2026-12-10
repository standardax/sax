package codex

import "testing"

// An id that started as one kind and completed as another is a new item, never an index into the
// other kind's list (which panicked); a command still running when the stream ended never reads
// as a success.
func TestParseKindChangeAndUnfinished(t *testing.T) {
	res, err := Parse([]byte(`{"type":"item.started","item":{"id":"x","type":"file_change","status":"in_progress"}}
{"type":"item.completed","item":{"id":"x","type":"command_execution","command":"ls","exit_code":0,"status":"completed"}}
`))
	if err != nil && len(res.Events.Commands) != 1 {
		t.Fatalf("%v %+v", err, res.Events.Commands)
	}
	if len(res.Events.Commands) != 1 || res.Events.Commands[0].Line != "ls" {
		t.Errorf("commands %+v", res.Events.Commands)
	}
	res, _ = Parse([]byte(`{"type":"item.started","item":{"id":"c1","type":"command_execution","command":"sleep 100","status":"in_progress"}}
`))
	if len(res.Events.Commands) != 1 || res.Events.Commands[0].ExitCode != -1 {
		t.Errorf("unfinished: %+v", res.Events.Commands)
	}
}
