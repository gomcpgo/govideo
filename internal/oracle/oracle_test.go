package oracle

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestMain lets the test binary stand in for an ffmpeg that does not end.
// Run as "stuck <file>" it adds a byte to the file and sleeps; as "stuck-once
// <file>" it does so only when the file is not there yet, and otherwise
// answers and ends.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && (os.Args[1] == "stuck" || os.Args[1] == "stuck-once") {
		_, err := os.Stat(os.Args[2])
		if f, e := os.OpenFile(os.Args[2], os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); e == nil {
			f.WriteString("x")
			f.Close()
		}
		if os.Args[1] == "stuck" || err != nil {
			time.Sleep(time.Hour)
		}
		fmt.Print("done")
		fmt.Fprint(os.Stderr, "log")
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// A run that does not end is killed and made once more, and no more.
func TestRunStuck(t *testing.T) {
	const each = 300 * time.Millisecond
	start := time.Now()
	_, _, err := runWithin(each, os.Args[0], []string{"stuck", filepath.Join(t.TempDir(), "runs")})
	if !errors.Is(err, errStuck) {
		t.Fatalf("error %v, want one that says the run did not end", err)
	}
	// The runs are counted by the time they took, not by the file: on a busy
	// machine one is killed before it has written there.
	if d := time.Since(start); d < 2*each || d > 2*each+20*time.Second {
		t.Errorf("took %v, want two runs of %v", d, each)
	}
}

// The second run's output is the answer when it ends.
func TestRunStuckOnce(t *testing.T) {
	runs := filepath.Join(t.TempDir(), "runs")
	// Long enough for a loaded machine to start the second run and hear from
	// it; the first is never heard from however long it is given.
	stdout, stderr, err := runWithin(5*time.Second, os.Args[0], []string{"stuck-once", runs})
	if err != nil {
		t.Fatal(err)
	}
	if string(stdout) != "done" || string(stderr) != "log" {
		t.Errorf("output %q and %q, want \"done\" and \"log\"", stdout, stderr)
	}
	if n, _ := os.ReadFile(runs); len(n) != 2 {
		t.Errorf("%d runs, want 2", len(n))
	}
}

// An error that is not a run cut short is returned at once, with what the
// program wrote.
func TestRunFails(t *testing.T) {
	_, _, err := runWithin(time.Minute, filepath.Join(t.TempDir(), "no-such-program"), nil)
	if err == nil || errors.Is(err, errStuck) {
		t.Errorf("error %v, want the one of a program that is not there", err)
	}
}

// One run may take a fifth of what go test allows the binary: two minutes
// of its usual ten.
func TestLimit(t *testing.T) {
	whole, ok := flag.Lookup("test.timeout").Value.(flag.Getter).Get().(time.Duration)
	if !ok {
		t.Fatal("go test's -timeout is not a duration any more: limit cannot read it")
	}
	if d := limit(); d != whole/5 {
		t.Errorf("limit %v with -timeout %v, want %v", d, whole, whole/5)
	}
}
