package api

import (
	"context"
	_ "embed"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/kickstart_idle.yaml
var kickstartIdleData []byte

// idleClock is a clock the test moves. It runs the timers that fall due.
type idleClock struct {
	mu     sync.Mutex
	now    time.Time
	timers map[int]idleTimer
	next   int
}

type idleTimer struct {
	at  time.Time
	run func()
}

func (c *idleClock) afterFunc(d time.Duration, run func()) func() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	id := c.next
	c.next++
	c.timers[id] = idleTimer{at: c.now.Add(d), run: run}
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, pending := c.timers[id]
		delete(c.timers, id)
		return pending
	}
}

func (c *idleClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var due []func()
	for id, timer := range c.timers {
		if !timer.at.After(c.now) {
			due = append(due, timer.run)
			delete(c.timers, id)
		}
	}
	c.mu.Unlock()
	for _, run := range due {
		run()
	}
}

func TestKickstartSessionGoesIdleOnlyWhenNobodyHasItOpen(t *testing.T) {
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name  string `yaml:"name"`
			Steps []struct {
				Connect string `yaml:"connect"`
				Topic   string `yaml:"topic"`
				Leave   string `yaml:"leave"`
				Minutes int    `yaml:"minutes"`
				Alive   bool   `yaml:"alive"`
			} `yaml:"steps"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(kickstartIdleData, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, test := range fixture.Cases {
		t.Run(test.Name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			clock := &idleClock{now: time.Unix(1, 0), timers: map[int]idleTimer{}}
			st := newKickstartSessions(kickstartEnv{
				ctx: ctx, afterFunc: clock.afterFunc, configPath: filepath.Join(t.TempDir(), "config.yaml"),
				loadConfig: func(context.Context) (*config.Config, error) { return config.BaseConfig(), nil },
				// The scan is no part of this: an accepted change would start the time over.
				spawn: func(func()) {},
			})
			hub := NewHub(&mockDataProvider{})
			hub.attachKickstart(st)
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				hub.Run(ctx)
			}()
			server := httptest.NewServer(http.HandlerFunc(hub.HandleUpgrade))
			defer func() {
				cancel()
				<-stopped
				server.Close()
			}()
			view, err := st.open(ctx, onboarding.ScopeFull)
			if err != nil {
				t.Fatal(err)
			}

			pages := map[string]*websocket.Conn{}
			showing := 0
			for _, step := range test.Steps {
				switch {
				case step.Connect != "":
					topic := TopicKickstart
					if step.Topic != "" {
						topic = ChannelTopic(step.Topic)
					} else {
						showing++
					}
					page, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
					if err != nil {
						t.Fatal(err)
					}
					page.SetReadLimit(-1)
					defer page.CloseNow()
					if err := wsjson.Write(ctx, page, ClientMessage{Type: MsgSubscribe, Channels: []ChannelSubscription{{Topic: topic}}}); err != nil {
						t.Fatal(err)
					}
					// The connected message, then the answer to the subscription.
					for range 2 {
						var message map[string]any
						if err := wsjson.Read(ctx, page, &message); err != nil {
							t.Fatal(err)
						}
					}
					pages[step.Connect] = page
				case step.Leave != "":
					_ = pages[step.Leave].CloseNow()
					showing--
				default:
					waitUntil(t, func() bool {
						st.mu.Lock()
						defer st.mu.Unlock()
						return st.watched == (showing > 0)
					})
					clock.advance(time.Duration(step.Minutes) * time.Minute)
					if _, err := st.get(view.ID); (err == nil) != step.Alive {
						t.Fatalf("after %d minutes the session is there: %v, want %v (%v)", step.Minutes, err == nil, step.Alive, err)
					}
				}
			}
		})
	}
}

func waitUntil(t *testing.T, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !done(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the server did not notice the page within five seconds")
		}
	}
}
