// Package teadrive runs a terminal program without a terminal: it sends the
// program a message, runs the commands that follow, and returns once each has
// answered or is waiting for something outside. Nothing in it sleeps.
package teadrive

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
)

// ErrStuck is a command that neither answered nor parked.
var ErrStuck = errors.New("a command of the program never ended")

// patience is how long one command may take. It bounds a broken test.
const patience = 30 * time.Second

// Driver holds a program and the commands it has running.
type Driver struct {
	Model tea.Model
	// Left reports whether the program asked to quit.
	Left    bool
	results chan tea.Msg
	parked  chan context.Context
	waiting []context.Context
	// pending is how many commands have not answered, and standing how many of
	// them SendUntil left running.
	pending, standing int
}

// New returns a driver for model, with the commands of its Init not yet run.
func New(model tea.Model) *Driver {
	return &Driver{Model: model, results: make(chan tea.Msg, 64), parked: make(chan context.Context, 64)}
}

// Park is for a fake that has not answered yet: Send returns while it waits,
// and it ends when ctx does.
func (d *Driver) Park(ctx context.Context) error {
	d.parked <- ctx
	<-ctx.Done()
	return ctx.Err()
}

// Send delivers message and runs everything that follows from it.
func (d *Driver) Send(message tea.Msg) error {
	d.update(message)
	return d.run(func() bool { return d.pending <= d.standing })
}

// SendUntil delivers message and runs what follows until done. It is for a
// program that starts a command meant to wait, such as one that watches a
// server. Commands still running then are left to run.
func (d *Driver) SendUntil(message tea.Msg, done func(tea.Model) bool) error {
	d.update(message)
	err := d.run(func() bool { return done(d.Model) })
	d.standing = d.pending
	return err
}

func (d *Driver) start(command tea.Cmd) {
	if command != nil {
		d.pending++
		go func() { d.results <- command() }()
	}
}

func (d *Driver) update(message tea.Msg) {
	next, command := d.Model.Update(message)
	d.Model = next
	d.start(command)
}

func (d *Driver) run(done func() bool) error {
	for {
		var still []context.Context
		for _, ctx := range d.waiting {
			if ctx.Err() != nil {
				// Its context ended, so its answer is on the way.
				d.pending++
				continue
			}
			still = append(still, ctx)
		}
		d.waiting = still
		if done() {
			d.standing = min(d.standing, d.pending)
			return nil
		}
		select {
		case ctx := <-d.parked:
			d.pending--
			d.waiting = append(d.waiting, ctx)
		case result := <-d.results:
			d.pending--
			switch m := result.(type) {
			case nil:
			case tea.BatchMsg:
				for _, command := range m {
					d.start(command)
				}
			case tea.QuitMsg:
				d.Left = true
			default:
				if !animates(m) {
					d.update(m)
				}
			}
		case <-time.After(patience):
			return ErrStuck
		}
	}
}

// animates reports a message that only asks for its own next one, for ever.
func animates(message tea.Msg) bool {
	if _, ok := message.(spinner.TickMsg); ok {
		return true
	}
	// The cursor's blink messages are not exported.
	return strings.HasPrefix(fmt.Sprintf("%T", message), "cursor.")
}
