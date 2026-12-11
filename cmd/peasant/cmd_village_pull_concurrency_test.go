package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/perf"
	"github.com/peasant-labs/peasant/internal/pull"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testkit/testwait"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/village"
	"github.com/peasant-labs/schema"
	"github.com/spf13/cobra"
)

//go:embed testdata/village_pull_concurrency.yaml
var villagePullConcurrencyYAML []byte

type villagePullConcurrencyFixture struct {
	RequiredNames []string `yaml:"requiredNames"`
	Cases         []struct {
		Name              string `yaml:"name"`
		ConcurrencyValues []int  `yaml:"concurrencyValues"`
	} `yaml:"cases"`
	MeasurementModes []villagePullMeasurementMode `yaml:"measurementModes"`
}

type villagePullMeasurementMode struct {
	Name        string `yaml:"name"`
	OmitFlag    bool   `yaml:"omitFlag"`
	Concurrency *int   `yaml:"concurrency"`
}

func loadVillagePullConcurrencyFixture(t *testing.T) villagePullConcurrencyFixture {
	t.Helper()
	var fixture villagePullConcurrencyFixture
	if err := testutil.DecodeNamedFixtureYAML(villagePullConcurrencyYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	return fixture
}

// TestVillagePullConcurrencyFixtures drives the bounded-parallel bulk pull
// against the collective village double. The double can hold its content
// reads on a gate or delay them, so a test observes the schedule itself —
// how many reads the server ever saw in flight — instead of inferring it
// from wall time.
func TestVillagePullConcurrencyFixtures(t *testing.T) {
	t.Parallel()
	fixture := loadVillagePullConcurrencyFixture(t)
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			switch c.Name {
			case "bounded reads stay within the concurrency limit and exceed one in flight":
				testVillagePullConcurrencyBounded(t)
			case "the production command at concurrency three holds three reads in flight":
				testVillagePullConcurrencyCLIHeldGate(t)
			case "concurrency one and the parallel schedule agree on a mixed corpus":
				testVillagePullConcurrencyEquivalence(t)
			case "cancel stops scheduling new reads and a re-run downloads only what is missing":
				testVillagePullConcurrencyCancelResume(t)
			case "invalid concurrency values are refused naming the allowed range":
				testVillagePullConcurrencyInvalidValues(t, c.ConcurrencyValues)
			case "concurrency at the maximum is accepted":
				testVillagePullConcurrencyMaximum(t)
			case "parallel progress reaches total on a terminal":
				testVillagePullConcurrencyProgress(t)
			default:
				t.Fatalf("unknown concurrency case %q", c.Name)
			}
		})
	}
}

// directPullSetup opens the store and builds the production pipeline the
// same way runCancelOnce does, so a scheduling test can drive the real
// collective driver in a goroutine and act while reads are in flight. The
// caller closes the returned store.
func directPullSetup(t *testing.T, dir string, server *testutil.CollectiveVillage) (*store.Store, *village.VillageClient, *pull.Pipeline) {
	t.Helper()
	db, err := openPreparedStore(t, string(defaults.ResolveDBFilePathWith(dir)))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	client := village.NewVillageClient(server.URL(), "test-api-key", nil)
	pullsRoot := string(defaults.ResolveVillagePullsDirPathWith(dir))
	pipeline := pull.NewPipeline(client, pull.NewFileSystem(pullsRoot), db,
		pull.SystemClock{},
		pull.Credentials{UserID: testutil.TestOwnerUserID, VillageURL: server.URL()},
		pullsRoot)
	return db, client, pipeline
}

// testVillagePullConcurrencyBounded proves the bound from the server's side:
// the double holds every content read on a gate, three signals arrive (three
// reads genuinely in flight at once, not a timing guess), the peak never
// passes the limit while the gate holds, and after release every transcript
// lands exactly once.
func testVillagePullConcurrencyBounded(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	server := newPullCollectiveDouble(t)
	ids := pullCollectiveTestIDs(9)
	seedPullTranscripts(t, server, ids, pullCollectiveAID)
	server.HoldPullContent()
	t.Cleanup(server.ReleasePullContent)

	db, client, pipeline := directPullSetup(t, dir, server)
	defer db.Close()

	cmd := &cobra.Command{Use: "pull"}
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetContext(context.Background())

	runErr := make(chan error, 1)
	go func() {
		runErr <- runVillageTranscriptsPullCollectives(cmd.Context(), cmd, db, client, pipeline,
			[]string{pullCollectiveAName}, collectivePullFlags{Concurrency: 3})
	}()

	// Wake source: the double signals each content GET as it enters and the
	// gate holds all three workers, so no fourth read can start and no read
	// can finish before the release.
	for i := 0; i < 3; i++ {
		testwait.Receive(t, server.PullContentEntered(), "a content read entered the held gate")
	}
	// Negative check behind that barrier, without blocking (TESTING.md,
	// negative assertions): no fourth entry has arrived, and the server's
	// in-flight peak, read below and again after the run, is exactly the bound.
	select {
	case id := <-server.PullContentEntered():
		t.Fatalf("a fourth content read entered while three workers were held by the gate (transcript %s): the concurrency bound is not enforced", id)
	default:
	}
	if peak := server.PullContentInFlightPeak(); peak != 3 {
		t.Fatalf("while the gate holds, in-flight peak = %d, want exactly the bound 3", peak)
	}
	server.ReleasePullContent()

	if err := <-runErr; err != nil {
		t.Fatalf("bounded pull must exit 0, got %v (stdout=%q stderr=%q)", err, stdout.String(), stderr.String())
	}
	if peak := server.PullContentInFlightPeak(); peak != 3 {
		t.Errorf("in-flight peak after the run = %d, want 3 (never above the bound, and above one)", peak)
	}
	if !strings.Contains(stdout.String(), "pulled 9") || !strings.Contains(stdout.String(), "failed 0") {
		t.Errorf("summary must report 9 pulled and 0 failed; stdout=%q", stdout.String())
	}
	for _, id := range ids {
		if got := server.ContentCalls(id); got != 1 {
			t.Errorf("transcript %s must be read once, got %d content calls", id, got)
		}
	}
	db.Close()
	if n := countPulledRows(t, dir); n != len(ids) {
		t.Errorf("bounded pull must land all %d transcripts, got %d rows", len(ids), n)
	}
}

// testVillagePullConcurrencyCLIHeldGate proves the flag reaches the pool
// through the production command: the real root command runs in a goroutine
// with --concurrency 3 against the held gate, three reads genuinely enter
// at once, the peak is exactly 3 while held, and after release the run
// completes cleanly. A wiring regression that forced the serial schedule
// would never deliver the third entry signal.
func testVillagePullConcurrencyCLIHeldGate(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	server := newPullCollectiveDouble(t)
	ids := pullCollectiveTestIDs(9)
	seedPullTranscripts(t, server, ids, pullCollectiveAID)
	server.HoldPullContent()
	t.Cleanup(server.ReleasePullContent)
	writeCredsAt(t, dir, server.URL())

	root := newTestRoot()
	root.AddCommand(BuildVillageCommand())
	var buf bytes.Buffer
	root.SetOut(&buf)
	root.SetErr(&buf)
	root.SetArgs([]string{"--data-dir", dir, "--config-dir", dir, "--state-dir", dir,
		"village", "transcripts", "pull", "--collective", pullCollectiveAName, "--concurrency", "3"})

	runErr := make(chan error, 1)
	go func() { runErr <- root.Execute() }()

	for i := 0; i < 3; i++ {
		testwait.Receive(t, server.PullContentEntered(), "a content read entered the held gate")
	}
	// Negative check behind that barrier, without blocking (TESTING.md,
	// negative assertions); the in-flight peak below carries the bound.
	select {
	case id := <-server.PullContentEntered():
		server.ReleasePullContent()
		<-runErr
		t.Fatalf("a fourth content read entered while three workers were held by the gate (transcript %s): the bound is not enforced through the production command; out=%q", id, buf.String())
	default:
	}
	if peak := server.PullContentInFlightPeak(); peak != 3 {
		server.ReleasePullContent()
		<-runErr
		t.Fatalf("through the production command at --concurrency 3, in-flight peak = %d while held, want exactly 3", peak)
	}
	server.ReleasePullContent()

	if err := <-runErr; err != nil {
		t.Fatalf("production-command pull must exit 0, got %v (out=%q)", err, buf.String())
	}
	if peak := server.PullContentInFlightPeak(); peak != 3 {
		t.Errorf("in-flight peak after the run = %d, want 3", peak)
	}
	if !strings.Contains(buf.String(), "pulled 9") || !strings.Contains(buf.String(), "failed 0") {
		t.Errorf("summary must report 9 pulled and 0 failed; out=%q", buf.String())
	}
	for _, id := range ids {
		if got := server.ContentCalls(id); got != 1 {
			t.Errorf("transcript %s must be read once, got %d content calls", id, got)
		}
	}
	if n := countPulledRows(t, dir); n != len(ids) {
		t.Errorf("production-command pull must land all %d transcripts, got %d rows", len(ids), n)
	}
}

// mixedCorpusRun runs one bulk pull of a five-transcript corpus whose second
// transcript always fails, in a fresh sandbox against a fresh double, and
// returns everything observable: exit error, parsed JSON envelope, and the
// landed rows by transcript.
type mixedCorpusRun struct {
	out      string
	err      error
	envelope jsonPullCollective
	rows     map[schema.TranscriptID]string
}

func runMixedCorpus(t *testing.T, concurrency int) mixedCorpusRun {
	t.Helper()
	dir := t.TempDir()
	server := newPullCollectiveDouble(t)
	ids := pullCollectiveTestIDs(5)
	seedPullTranscripts(t, server, ids, pullCollectiveAID)
	server.FailPullContent(ids[1], true)
	writeCredsAt(t, dir, server.URL())

	// Seed one already-current transcript by pulling it on its own first, so
	// the bulk run's skip gate reports it up-to-date in both schedules.
	if preOut, preErr := runVillage(t, dir, "transcripts", "pull", ids[0].String()); preErr != nil {
		t.Fatalf("concurrency %d: seed pull of transcript %s must exit 0, got %v (out=%q)", concurrency, ids[0], preErr, preOut)
	}

	out, err := runVillage(t, dir, "transcripts", "pull", "--collective", pullCollectiveAName,
		"--concurrency", strconv.Itoa(concurrency), "--json")
	run := mixedCorpusRun{out: out, err: err, rows: map[schema.TranscriptID]string{}}
	// The JSON object leads the captured output; a trailing cobra error
	// line follows it when the run fails, so decode exactly one value.
	if decErr := json.NewDecoder(strings.NewReader(out)).Decode(&run.envelope); decErr != nil {
		t.Fatalf("concurrency %d: decode json envelope: %v\nout=%q", concurrency, decErr, out)
	}
	db, openErr := openPreparedStore(t, string(defaults.ResolveDBFilePathWith(dir)))
	if openErr != nil {
		t.Fatal(openErr)
	}
	defer db.Close()
	rows, listErr := db.ListPulledTranscripts(t.Context())
	if listErr != nil {
		t.Fatal(listErr)
	}
	for _, row := range rows {
		run.rows[row.TranscriptID] = row.ContentHash
	}
	return run
}

// testVillagePullConcurrencyEquivalence proves schedule invariance on a mixed
// corpus: concurrency 1 and a parallel schedule land the same transcripts,
// report the same per-transcript statuses in the same listed order with the
// same totals, and fail the same way — one transcript's failure stops
// neither schedule and the exit is non-zero in both.
func testVillagePullConcurrencyEquivalence(t *testing.T) {
	t.Helper()
	ids := pullCollectiveTestIDs(5)
	wantTotals := jsonPullCollectiveTotals{Pulled: 3, UpToDate: 1, Failed: 1, Total: 5}

	runs := map[string]mixedCorpusRun{
		"serial":   runMixedCorpus(t, 1),
		"parallel": runMixedCorpus(t, pull.DefaultPullConcurrency),
	}
	for mode, run := range runs {
		if run.err == nil {
			t.Fatalf("%s run: a corpus with one failure must exit non-zero; out=%q", mode, run.out)
		}
		if !strings.Contains(run.err.Error(), "1 of 5 transcripts did not pull") {
			t.Errorf("%s run: must report 1 of 5 transcripts did not pull; got %v (out=%q)", mode, run.err, run.out)
		}
		if run.envelope.Totals != wantTotals {
			t.Errorf("%s run: totals = %+v, want %+v", mode, run.envelope.Totals, wantTotals)
		}
		if len(run.envelope.Results) != len(ids) {
			t.Fatalf("%s run: %d results, want %d", mode, len(run.envelope.Results), len(ids))
		}
		for i, wantID := range ids {
			result := run.envelope.Results[i]
			if result.TranscriptID != wantID.String() {
				t.Errorf("%s run: result %d is %s, want listed order %s", mode, i, result.TranscriptID, wantID)
			}
			wantStatus := "pulled"
			if wantID == ids[0] {
				wantStatus = pull.PullStatusUpToDate.String()
			}
			if wantID == ids[1] {
				wantStatus = pull.PullStatusError.String()
			}
			if result.Status != wantStatus {
				t.Errorf("%s run: transcript %s status = %q, want %q", mode, wantID, result.Status, wantStatus)
			}
			if wantID == ids[1] && result.Error == "" {
				t.Errorf("%s run: failing transcript %s must carry its error", mode, wantID)
			}
			if wantID != ids[1] && result.AssociationMetadata != nil && result.AssociationMetadata.Warning != nil {
				t.Errorf("%s run: successful transcript %s must carry no metadata warning, got %+v", mode, wantID, result.AssociationMetadata.Warning)
			}
			if wantID != ids[1] {
				if _, landed := run.rows[wantID]; !landed {
					t.Errorf("%s run: transcript %s must land despite the sibling failure", mode, wantID)
				}
			}
		}
		if _, landed := run.rows[ids[1]]; landed {
			t.Errorf("%s run: failing transcript %s must not land a row", mode, ids[1])
		}
	}
	serial, parallel := runs["serial"], runs["parallel"]
	if len(serial.rows) != len(parallel.rows) {
		t.Errorf("landed rows differ by schedule: serial %d, parallel %d", len(serial.rows), len(parallel.rows))
	}
	for id, hash := range serial.rows {
		if parallel.rows[id] != hash {
			t.Errorf("transcript %s landed hash differs by schedule: serial %q, parallel %q", id, hash, parallel.rows[id])
		}
	}
	// Association-metadata state must agree by schedule. The observation
	// timestamp legitimately differs between runs, so only the state code
	// (and its presence) is compared.
	for i := range serial.envelope.Results {
		serialMeta := serial.envelope.Results[i].AssociationMetadata
		parallelMeta := parallel.envelope.Results[i].AssociationMetadata
		serialState, parallelState := "", ""
		if serialMeta != nil {
			serialState = string(serialMeta.State)
		}
		if parallelMeta != nil {
			parallelState = string(parallelMeta.State)
		}
		if serialState != parallelState {
			t.Errorf("result %d (%s): association-metadata state differs by schedule: serial %q, parallel %q",
				i, serial.envelope.Results[i].TranscriptID, serialState, parallelState)
		}
	}
}

// testVillagePullConcurrencyCancelResume proves cancellation under
// parallelism: with two reads held in flight and three more queued, a cancel
// stops scheduling (the queued transcripts never reach the server), leaves
// no partial copy, and a re-run downloads each missing transcript while the
// server's per-transcript counts show the held reads were the only repeats.
func testVillagePullConcurrencyCancelResume(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	server := newPullCollectiveDouble(t)
	ids := pullCollectiveTestIDs(5)
	seedPullTranscripts(t, server, ids, pullCollectiveAID)
	server.HoldPullContent()
	t.Cleanup(server.ReleasePullContent)

	db, client, pipeline := directPullSetup(t, dir, server)

	// A profile collector rides the run so the cancelled run's outcome
	// counters are checked too: listed positions that never recorded an
	// outcome must not count as failed transcripts.
	collector := perf.NewCollector()
	ctx, cancel := context.WithCancel(perf.ContextWithRecorder(context.Background(), collector))
	defer cancel()
	cmd := &cobra.Command{Use: "pull"}
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetContext(ctx)

	runErr := make(chan error, 1)
	go func() {
		runErr <- runVillageTranscriptsPullCollectives(cmd.Context(), cmd, db, client, pipeline,
			[]string{pullCollectiveAName}, collectivePullFlags{Concurrency: 2})
	}()

	for i := 0; i < 2; i++ {
		testwait.Receive(t, server.PullContentEntered(), "a content read entered the held gate")
	}
	cancel()
	server.ReleasePullContent()

	runFailure := <-runErr
	db.Close()
	if runFailure == nil {
		t.Fatal("a cancelled parallel pull must exit non-zero")
	}
	if !strings.Contains(runFailure.Error(), "cancelled after 0 of 5") {
		t.Errorf("cancel must report cancelled after 0 of 5 (both reads were in flight); got: %v", runFailure)
	}
	counted := map[perf.CounterName]int64{}
	for _, event := range collector.Events() {
		if event.Kind == perf.EventKindCounter {
			counted[event.CounterName] += event.CounterValue
		}
	}
	for _, name := range []perf.CounterName{perf.CounterPullTranscriptsPulled, perf.CounterPullTranscriptsUpToDate, perf.CounterPullTranscriptsFailed} {
		if counted[name] != 0 {
			t.Errorf("cancelled run counter %s = %d, want 0: nothing completed, and unrecorded positions are not failures", name, counted[name])
		}
	}
	for i, id := range ids {
		want := 1
		if i >= 2 {
			want = 0
		}
		if got := server.ContentCalls(id); got != want {
			t.Errorf("transcript %s: %d content calls in the cancelled run, want %d (only the held wave entered)", id, got, want)
		}
		if _, statErr := os.Stat(pullDirFor(t, dir, server.URL(), id)); !os.IsNotExist(statErr) {
			t.Errorf("cancelled transcript %s must leave no pull directory (stat err=%v)", id, statErr)
		}
	}
	host := strings.TrimPrefix(server.URL(), "http://")
	installRoots, globErr := filepath.Glob(filepath.Join(string(defaults.ResolveVillagePullsDirPathWith(dir)), host, ".install-*"))
	if globErr != nil {
		t.Fatalf("list install roots: %v", globErr)
	}
	if len(installRoots) != 0 {
		t.Errorf("cancelled run must leave no install staging, found %v", installRoots)
	}
	if n := countPulledRows(t, dir); n != 0 {
		t.Fatalf("cancelled run must land no rows, got %d", n)
	}

	writeCredsAt(t, dir, server.URL())
	out, err := runVillage(t, dir, "transcripts", "pull", "--collective", pullCollectiveAName, "--concurrency", "2")
	if err != nil {
		t.Fatalf("resume pull must exit 0, got err=%v out=%q", err, out)
	}
	if n := countPulledRows(t, dir); n != len(ids) {
		t.Errorf("resume must land all %d transcripts, got %d rows (out=%q)", len(ids), n, out)
	}
	for i, id := range ids {
		want := 1
		if i < 2 {
			want = 2
		}
		if got := server.ContentCalls(id); got != want {
			t.Errorf("transcript %s: %d total content calls after resume, want %d", id, got, want)
		}
	}
	if !strings.Contains(out, "pulled 5") || !strings.Contains(out, "failed 0") {
		t.Errorf("resume summary must report 5 pulled and 0 failed; out=%q", out)
	}
}

// testVillagePullConcurrencyInvalidValues drives each refused flag value
// from the fixture through the production command: the refusal names the
// allowed range, happens before the village is contacted, and lands nothing.
func testVillagePullConcurrencyInvalidValues(t *testing.T, values []int) {
	t.Helper()
	if len(values) == 0 {
		t.Fatal("fixture carries no invalid concurrency values")
	}
	for _, value := range values {
		dir := t.TempDir()
		server := newPullCollectiveDouble(t)
		seedPullTranscripts(t, server, pullCollectiveTestIDs(1), pullCollectiveAID)
		writeCredsAt(t, dir, server.URL())

		out, err := runVillage(t, dir, "transcripts", "pull", "--collective", pullCollectiveAName,
			"--concurrency="+strconv.Itoa(value))
		if err == nil {
			t.Fatalf("--concurrency %d: expected refusal, got success (out=%q)", value, out)
		}
		msg := err.Error() + out
		if !strings.Contains(msg, "--concurrency") || !strings.Contains(msg, "between 1 and 8") {
			t.Errorf("--concurrency %d: refusal must name the flag and the allowed range; err=%v out=%q", value, err, out)
		}
		if got := server.PullListCalls(); got != 0 {
			t.Errorf("--concurrency %d: refused run must not contact the village listing, got %d list calls", value, got)
		}
		if n := countPulledRows(t, dir); n != 0 {
			t.Errorf("--concurrency %d: refused run must land nothing, got %d rows", value, n)
		}
	}

	// Refused before credentials: with no credentials written at all, an
	// out-of-range value must still draw the range refusal, not a login
	// error, and the village must see no contact.
	dir := t.TempDir()
	server := newPullCollectiveDouble(t)
	seedPullTranscripts(t, server, pullCollectiveTestIDs(1), pullCollectiveAID)
	out, err := runVillage(t, dir, "transcripts", "pull", "--collective", pullCollectiveAName,
		"--concurrency="+strconv.Itoa(pull.MaxPullConcurrency+1))
	if err == nil {
		t.Fatalf("no-credentials refusal: expected the range error, got success (out=%q)", out)
	}
	msg := err.Error() + out
	if !strings.Contains(msg, "--concurrency") || !strings.Contains(msg, "between 1 and 8") {
		t.Errorf("no-credentials refusal must name the flag and the allowed range; err=%v out=%q", err, out)
	}
	if strings.Contains(msg, "not logged in") {
		t.Errorf("no-credentials refusal must be the range error, not a login error; err=%v out=%q", err, out)
	}
	if got := server.PullListCalls(); got != 0 {
		t.Errorf("no-credentials refusal must not contact the village listing, got %d list calls", got)
	}
	if n := countPulledRows(t, dir); n != 0 {
		t.Errorf("no-credentials refusal must land nothing, got %d rows", n)
	}
}

// testVillagePullConcurrencyMaximum proves the top of the range runs a bulk
// pull to completion.
func testVillagePullConcurrencyMaximum(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	server := newPullCollectiveDouble(t)
	ids := pullCollectiveTestIDs(3)
	seedPullTranscripts(t, server, ids, pullCollectiveAID)
	writeCredsAt(t, dir, server.URL())

	out, err := runVillage(t, dir, "transcripts", "pull", "--collective", pullCollectiveAName,
		"--concurrency", strconv.Itoa(pull.MaxPullConcurrency))
	if err != nil {
		t.Fatalf("maximum concurrency pull must exit 0, got err=%v out=%q", err, out)
	}
	if n := countPulledRows(t, dir); n != len(ids) {
		t.Errorf("maximum concurrency pull must land %d transcripts, got %d rows", len(ids), n)
	}
	if !strings.Contains(out, "pulled 3") || !strings.Contains(out, "failed 0") {
		t.Errorf("summary must report 3 pulled and 0 failed; out=%q", out)
	}
}

// TestVillagePullConcurrencyMeasurement measures the same synthetic corpus
// under the serial schedule, the default, and the maximum against a
// latency-injected village double (60 ms per content GET, 12 transcripts),
// logging wall time, content-request count, and the server-observed
// in-flight peak for each. It asserts the schedule invariants (same request
// count at every parallelism, peak within the bound); the logged numbers
// are the reproducible measurement for the change, not an assertion on
// wall time, which no test can portably pin.
//
// Reproduce with:
//
//	go test -race ./cmd/peasant/ -run TestVillagePullConcurrencyMeasurement -v -count=1
func TestVillagePullConcurrencyMeasurement(t *testing.T) {
	t.Parallel()
	const (
		latency = 60 * time.Millisecond
		corpus  = 12
	)
	fixture := loadVillagePullConcurrencyFixture(t)
	if len(fixture.MeasurementModes) == 0 {
		t.Fatal("fixture carries no measurement modes")
	}
	for _, mode := range fixture.MeasurementModes {
		var effective int
		var flagArgs []string
		if mode.OmitFlag {
			if mode.Concurrency != nil {
				t.Fatalf("measurement mode %q: omitted flag with a concurrency value", mode.Name)
			}
			effective = pull.DefaultPullConcurrency
		} else {
			if mode.Concurrency == nil {
				t.Fatalf("measurement mode %q: explicit flag without a concurrency value", mode.Name)
			}
			effective = *mode.Concurrency
			flagArgs = []string{"--concurrency", strconv.Itoa(effective)}
		}

		dir := t.TempDir()
		server := newPullCollectiveDouble(t)
		ids := pullCollectiveTestIDs(corpus)
		seedPullTranscripts(t, server, ids, pullCollectiveAID)
		server.SetPullContentLatency(latency)
		writeCredsAt(t, dir, server.URL())

		args := append([]string{"transcripts", "pull", "--collective", pullCollectiveAName}, flagArgs...)
		started := time.Now()
		out, err := runVillage(t, dir, args...)
		wall := time.Since(started)
		if err != nil {
			t.Fatalf("%s: measurement pull must exit 0, got %v (out=%q)", mode.Name, err, out)
		}
		requests := 0
		for _, id := range ids {
			requests += server.ContentCalls(id)
		}
		peak := server.PullContentInFlightPeak()
		t.Logf("mode=%s omitted-flag=%t concurrency=%d wall=%s content-requests=%d peak-in-flight=%d corpus=%d latency=%s",
			mode.Name, mode.OmitFlag, effective, wall.Round(time.Millisecond), requests, peak, corpus, latency)
		if requests != corpus {
			t.Errorf("%s: %d content requests for a %d-transcript corpus, want one read per transcript at any parallelism",
				mode.Name, requests, corpus)
		}
		if peak > effective {
			t.Errorf("%s: in-flight peak %d exceeds the bound %d", mode.Name, peak, effective)
		}
		if effective == 1 {
			if peak != 1 {
				t.Errorf("serial mode: in-flight peak = %d, want exactly 1", peak)
			}
		} else if peak <= 1 {
			t.Errorf("%s: in-flight peak = %d, want above 1 so the bound demonstrably reaches the pool as parallelism", mode.Name, peak)
		}
	}
}

// testVillagePullConcurrencyProgress proves the done/total bar reaches the
// total under parallelism — including when one transcript failed, because a
// recorded failure is still a completed transcript for progress purposes,
// exactly as in the serial run. The terminal copy drains asynchronously, so
// the wait is deadline-bounded (testwait.Until names that reason).
func testVillagePullConcurrencyProgress(t *testing.T) {
	t.Helper()
	master, terminal := openTestTerminal(t)
	setTestTerminalSize(t, terminal, 24, 80)
	out := newSignalWriter("6/6")
	copied := make(chan struct{})
	go func() { _, _ = io.Copy(out, master); close(copied) }()
	t.Cleanup(func() { _ = terminal.Close(); _ = master.Close(); <-copied })

	dir := t.TempDir()
	server := newPullCollectiveDouble(t)
	ids := pullCollectiveTestIDs(6)
	seedPullTranscripts(t, server, ids, pullCollectiveAID)
	server.FailPullContent(ids[2], true)
	server.SetPullContentLatency(10 * time.Millisecond)

	db, client, pipeline := directPullSetup(t, dir, server)
	defer db.Close()

	cmd := &cobra.Command{Use: "pull"}
	var stdout bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(terminal)
	cmd.SetContext(context.Background())

	runErr := runVillageTranscriptsPullCollectives(cmd.Context(), cmd, db, client, pipeline,
		[]string{pullCollectiveAName}, collectivePullFlags{Concurrency: 3})
	if runErr == nil || !strings.Contains(runErr.Error(), "1 of 6 transcripts did not pull") {
		t.Fatalf("parallel run with one failure must report 1 of 6 transcripts did not pull; got %v", runErr)
	}
	testwait.Until(t, "the terminal kept the completed 6/6 bar", func() bool {
		return strings.Contains(out.String(), "6/6")
	})
}
