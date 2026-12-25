package setup

import (
	"errors"
	"testing"
)

// TestCloseSettlesTheSaves closes setup while a save runs. Close waits for that
// save, reports it, and lets no later one write.
func TestCloseSettlesTheSaves(t *testing.T) {
	t.Parallel()
	program := &Program{}
	started, finish, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := program.saves.run(func() (savedNote, error) {
			close(started)
			<-finish
			return "", nil
		})
		ended <- err
	}()
	<-started
	closed := make(chan bool, 1)
	go func() { closed <- program.Close() }()
	select {
	case <-closed:
		t.Fatal("setup closed while a save was running")
	default:
	}
	close(finish)
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	if !<-closed {
		t.Error("a finished save is not reported")
	}
	if _, err := program.saves.run(func() (savedNote, error) {
		t.Error("a save ran after setup closed")
		return "", nil
	}); !errors.Is(err, errClosed) {
		t.Errorf("a save after setup closed: %v", err)
	}

	refused := &Program{}
	if _, err := refused.saves.run(func() (savedNote, error) { return "", errConfigMoved }); !errors.Is(err, errConfigMoved) {
		t.Fatal(err)
	}
	if refused.Close() {
		t.Error("a save that failed is reported as saved")
	}
}
