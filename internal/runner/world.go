package runner

import "fmt"

// startWorld resolves the run's credentials and starts what runs beside the agent before Reset:
// the sidecars (services, inboxes, the browser) in one group, the inboxes and the services.
func (r *run) startWorld() error {
	if err := r.loadCredentials(); err != nil {
		return refuse(err) // a key or token not set or unreadable: nothing has run
	}
	if err := r.writeHarnessKey(); err != nil {
		return err
	}
	if err := r.startSidecarGroup(); err != nil {
		return err
	}
	if err := r.startMail(); err != nil {
		return fmt.Errorf("inboxes: %w", err)
	}
	if err := r.initServices(); err != nil {
		return fmt.Errorf("services: %w", err)
	}
	return nil
}
