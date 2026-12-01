package cli

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	captureTailDefaultMax = 2 << 20
	captureTailInterval   = time.Second
)

// captureTailCommand is the hidden stream capture of the generated workflow's Kamal step:
// everything read from stdin is written to stdout at once, exactly as it arrived, while the
// newest --max-bytes are kept and periodically snapshotted to PATH (write a temporary file,
// then rename), so the file is always a complete recent copy even when the run is killed.
//
// It is built never to disturb the deploy: a failing snapshot only stops capturing, a closed
// stdout only stops passing output through, and SIGPIPE, SIGTERM, SIGINT and SIGHUP never end
// it before its input does (the signals trigger a final snapshot instead).
func captureTailCommand(e *Env, args []string) error {
	f := newFlags("capture-tail")
	max := f.Int("max-bytes", captureTailDefaultMax, "")
	if err := f.Parse(args); err != nil || f.NArg() != 1 || *max < 1 {
		return errors.New("usage: kamal-autodeploy capture-tail [--max-bytes N] FILE")
	}
	signal.Ignore(syscall.SIGPIPE)
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(sigs)
	captureTail(e.In, e.Out, f.Arg(0), *max, captureTailInterval, sigs)
	return nil
}

// tailRing keeps the newest max bytes written to it.
type tailRing struct {
	mu        sync.Mutex
	max       int
	buf       []byte
	truncated bool
	dirty     bool
}

func (r *tailRing) add(p []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buf = append(r.buf, p...)
	if len(r.buf) > r.max {
		r.truncated = true
	}
	if len(r.buf) > 2*r.max {
		n := copy(r.buf, r.buf[len(r.buf)-r.max:])
		r.buf = r.buf[:n]
	}
	r.dirty = true
}

// snapshot returns the kept bytes and clears the dirty flag.
func (r *tailRing) snapshot() ([]byte, bool, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.dirty {
		return nil, false, false
	}
	r.dirty = false
	b := r.buf
	if len(b) > r.max {
		b = b[len(b)-r.max:]
	}
	return append([]byte(nil), b...), r.truncated, true
}

// captureTail copies in to out immediately and keeps the newest max bytes in path.
func captureTail(in io.Reader, out io.Writer, path string, max int, interval time.Duration, sigs <-chan os.Signal) {
	ring := &tailRing{max: max}
	var fileMu sync.Mutex
	failed := false
	flush := func() {
		fileMu.Lock()
		defer fileMu.Unlock()
		if failed {
			return
		}
		b, truncated, ok := ring.snapshot()
		if !ok {
			return
		}
		if truncated {
			b = dropMidStreamStart(b)
		}
		if err := writeFileAtomic(path, b); err != nil {
			failed = true // stop capturing; pass-through carries on
		}
	}
	// An empty snapshot up front means a missing file never has to be guessed at.
	if err := writeFileAtomic(path, nil); err != nil {
		failed = true
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				flush()
			case <-sigs:
				flush()
			case <-done:
				return
			}
		}
	}()
	buf := make([]byte, 32*1024)
	passing := true
	for {
		n, err := in.Read(buf)
		if n > 0 {
			// Keep the chunk before forwarding it, so output that has been seen is output a
			// signal-triggered snapshot can already include.
			ring.add(buf[:n])
			if passing {
				if _, werr := out.Write(buf[:n]); werr != nil {
					passing = false
				}
			}
		}
		if err != nil {
			break
		}
	}
	close(done)
	wg.Wait()
	flush()
}

func writeFileAtomic(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// tailBodyFragment matches a line made only of base64 characters, of any length: the last
// line of a key body is usually short, and a truncated tail cannot tell it from the body.
var tailBodyFragment = regexp.MustCompile(`^[A-Za-z0-9+/=]+$`)

// dropMidStreamStart prepares a log that starts in the middle of the output: the partial
// first line goes; an END PRIVATE KEY marker that comes before any BEGIN closes a key whose
// body was cut off, so everything through it goes (a BEGIN right after it, even on the same
// line, is kept); leading lines made only of base64 characters go too, whatever their length,
// since the key they belong to may have been cut off before its END.
func dropMidStreamStart(b []byte) []byte {
	i := bytes.IndexByte(b, '\n')
	if i < 0 {
		return nil
	}
	lines := strings.SplitAfter(string(b[i+1:]), "\n")
	// Lines are classified in their normalised form (see structuralLine) but kept raw, so a
	// known secret after a marker still matches byte for byte in the summary.
	for idx := 0; idx < len(lines); {
		c, offs := structuralLineOffsets(lines[idx])
		begin, end := pemBegin.FindStringIndex(c), pemEnd.FindStringIndex(c)
		if begin != nil && (end == nil || begin[0] < end[0]) {
			break
		}
		if end == nil {
			idx++
			continue
		}
		rest := lines[idx][rawOffset(lines[idx], offs, end[1]):]
		lines = lines[idx+1:]
		idx = 0
		if strings.TrimRight(rest, "\r\n") != "" {
			if !strings.HasSuffix(rest, "\n") {
				rest += "\n"
			}
			lines = append([]string{rest}, lines...)
		}
	}
	for len(lines) > 0 && tailBodyFragment.MatchString(strings.TrimSpace(structuralLine(lines[0]))) {
		lines = lines[1:]
	}
	return []byte(strings.Join(lines, ""))
}
