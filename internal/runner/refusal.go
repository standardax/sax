package runner

// Refusal is an error that refused a run before anything ran: an unknown harness, a keyless run
// it can't hold, an unpriced model under a spend cap, a folder that already holds a run, or a key
// or token that isn't set or can't be read. A command exits 2 for it, where a run that started and
// couldn't be made exits 1 (cli.ExitCode).
type Refusal struct{ Err error }

// Error is the refusal's message.
func (e *Refusal) Error() string { return e.Err.Error() }

// Unwrap is the refusal's error.
func (e *Refusal) Unwrap() error { return e.Err }

// refuse wraps err in Refusal; nil stays nil.
func refuse(err error) error {
	if err == nil {
		return nil
	}
	return &Refusal{Err: err}
}
