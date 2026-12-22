package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// failure-summary runs in an always-run step after Kamal. It writes structured facts about a
// failed unit to $GITHUB_STEP_SUMMARY: the phase, the exit status, the duration and at most a
// few lines that match an explicit allowlist of known Kamal and Docker error messages (cut to
// the matched message, length-capped and redacted). No other output is ever included; the
// summary points to the job log for it. It needs no Upstate, never fails the job (every
// problem is a notice) and writes nothing when Kamal succeeded.

// summaryMaxScan bounds how much of a file is scanned: the whole log is streamed through
// the redactor (so a private key block is tracked from its BEGIN line), and only for a file
// larger than this does scanning start at its tail. Memory stays bounded either way.
var summaryMaxScan int64 = 256 << 20

const (
	summaryMaxLineBytes = 2048
	minSecretLen        = 6
)

var (
	secretEnvName = regexp.MustCompile(`(?i)(token|secret|passw(or)?d|credential|api[_-]?key|private[_-]?key|_key$)`)
	pemBegin      = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY[A-Z0-9 ]*-----`)
	pemEnd        = regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY[A-Z0-9 ]*-----`)
	ansi          = regexp.MustCompile(`\x1b(?:\[[0-9;:<=>?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)?|[@-Z\\-_])`)
	// Order matters little: each replaces its whole match.
	secretPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(?:proxy-)?authorization["']?\s*(?::|=>|=)[^\n]*`),
		regexp.MustCompile(`(?i)\bBearer\s+[^\s,;]+`),
		regexp.MustCompile(`(?i)\b(?:set-)?cookie["']?\s*(?::|=>)[^\n]*`),
		regexp.MustCompile(`\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\b`),
		regexp.MustCompile(`\b(?:AKIA[A-Z0-9]{16}|sk_live_[A-Za-z0-9]+|gh[pousr]_[A-Za-z0-9]+|github_pat_[A-Za-z0-9_]+|xox[bap]-[A-Za-z0-9-]+)\b`),
		regexp.MustCompile(`ups_[a-z]+_[A-Za-z0-9_-]{8,}`),
		// Credentials in a URL, including password-only ones such as redis://:password@host.
		regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s/@:]*:[^\s/@]+@`),
		regexp.MustCompile(`(?i)[?&][a-z0-9_.\-]*(?:token|api[_-]?key|secret|password|signature)[a-z0-9_.\-]*=[^&\s#]*`),
		regexp.MustCompile(`(?i)["']?\b[a-z0-9_\-]*(?:database[_-]?url|password|passwd|secret|token|credential|api[_-]?key|private[_-]?key)[a-z0-9_\-]*["']?\s*(?:=>|[:=])\s*(?:"[^"\n]*"|'[^'\n]*'|[^\s,;}]+)`),
	}
)

// secretRedactor removes known secret values and common secret shapes from one line at a
// time. It cannot promise to find a secret it has no pattern for.
type secretRedactor struct {
	secrets []string
	inPEM   bool
}

// newSecretRedactor knows the secret values in environ. A variable named in explicit is a
// configured secret: its value is redacted whatever the name and however short it is. Other
// variables count only when their names look like secrets and the value has minSecretLen
// characters.
func newSecretRedactor(environ []string, explicit ...string) *secretRedactor {
	seen := map[string]bool{}
	var secrets []string
	isExplicit := map[string]bool{}
	for _, n := range explicit {
		isExplicit[n] = true
	}
	addVariants := func(form string) {
		for _, variant := range secretVariants(form) {
			if variant != "" && !seen[variant] {
				seen[variant] = true
				secrets = append(secrets, variant)
			}
		}
	}
	add := func(v string, min int) {
		// Variants are built from the exact value (a trailing newline or space is part of what
		// a shell prints), the trimmed one (the form that usually appears in logs) and the
		// terminal-normalised forms (what the displayed line looks like after cleaning).
		trimmed := strings.TrimSpace(v)
		if len(trimmed) < min || pemBegin.MatchString(trimmed) || pemEnd.MatchString(trimmed) {
			return
		}
		for _, form := range []string{v, trimmed, structuralLine(v), cleanLine(v), strings.TrimSpace(structuralLine(v)), strings.TrimSpace(cleanLine(v))} {
			if len(strings.TrimSpace(form)) >= min && form != "" {
				addVariants(form)
			}
		}
	}
	for _, kv := range environ {
		name, value, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		min := minSecretLen
		switch {
		case isExplicit[name]:
			min = 1
		case !secretEnvName.MatchString(name):
			continue
		}
		add(value, min)
		if strings.Contains(value, "\n") {
			for _, part := range strings.Split(value, "\n") {
				add(part, min)
			}
		}
	}
	sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	return &secretRedactor{secrets: secrets}
}

// secretVariants returns the secret and the forms shells and JSON make of it in output:
// Bash printf %q (backslash or ANSI-C quoting), Bash ${var@Q} single quoting, the bare
// '\” escape bash -x prints, and JSON string escaping.
func secretVariants(v string) []string {
	out := []string{v}
	add := func(s string) {
		for _, have := range out {
			if have == s {
				return
			}
		}
		out = append(out, s)
	}
	add(strings.ReplaceAll(v, "'", `'\''`))
	add(bashPrintfQ(v))
	add(bashQuoteQ(v))
	if !isASCII(v) {
		// Bash in the C locale treats every non-ASCII byte as non-printable.
		add(bashANSICBytes(v))
	}
	if raw, err := json.Marshal(v); err == nil {
		add(string(raw[1 : len(raw)-1]))
	}
	// json.Marshal escapes &, < and >; encoders that leave them literal print another form.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err == nil {
		raw := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
		if len(raw) >= 2 {
			add(string(raw[1 : len(raw)-1]))
		}
	}
	return out
}

func isASCII(v string) bool {
	for i := 0; i < len(v); i++ {
		if v[i] >= 0x80 {
			return false
		}
	}
	return true
}

// bashANSICBytes is the $'...' form Bash prints in the C locale, where every byte of a
// non-ASCII character is written as an octal escape.
func bashANSICBytes(v string) string {
	var b strings.Builder
	q := bashANSIC(v)
	for i := 0; i < len(q); i++ {
		if q[i] >= 0x80 {
			fmt.Fprintf(&b, `\%03o`, q[i])
			continue
		}
		b.WriteByte(q[i])
	}
	if strings.HasPrefix(q, "$'") {
		return b.String()
	}
	return "$'" + b.String() + "'"
}

// bashNeedsANSIC reports whether Bash quotes v in $'...' form: it holds a control
// character, a non-printable character, or bytes that are not valid UTF-8.
func bashNeedsANSIC(v string) bool {
	if !utf8.ValidString(v) {
		return true
	}
	for _, c := range v {
		if c < 0x20 || c == 0x7f || (c >= 0x80 && c <= 0x9f) {
			return true
		}
	}
	return false
}

// bashANSIC renders v as Bash's $'...' form, as printf %q and ${var@Q} both do.
func bashANSIC(v string) string {
	var b strings.Builder
	b.WriteString("$'")
	for i := 0; i < len(v); {
		r, size := utf8.DecodeRuneInString(v[i:])
		if r == utf8.RuneError && size == 1 {
			fmt.Fprintf(&b, `\%03o`, v[i])
			i++
			continue
		}
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\'':
			b.WriteString(`\'`)
		case r == '\a':
			b.WriteString(`\a`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == 0x1b:
			b.WriteString(`\E`)
		case r == '\f':
			b.WriteString(`\f`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\v':
			b.WriteString(`\v`)
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			for j := 0; j < size; j++ {
				fmt.Fprintf(&b, `\%03o`, v[i+j])
			}
		default:
			b.WriteString(v[i : i+size])
		}
		i += size
	}
	b.WriteString("'")
	return b.String()
}

// bashPrintfQ reproduces Bash 5 printf %q: empty is ”, control or non-printable
// content uses $'...', and otherwise shell metacharacters are backslash-escaped. A
// tilde is escaped only at the start or after ':' or '=', and '#' only at the start.
func bashPrintfQ(v string) string {
	if v == "" {
		return "''"
	}
	if bashNeedsANSIC(v) {
		return bashANSIC(v)
	}
	var b strings.Builder
	prev := rune(0)
	for i, c := range v {
		switch {
		case strings.ContainsRune(" \\'\"`$!*?[]^(){}<>|&;,", c),
			c == '~' && (i == 0 || prev == ':' || prev == '='),
			c == '#' && i == 0:
			b.WriteByte('\\')
		}
		b.WriteRune(c)
		prev = c
	}
	return b.String()
}

// bashQuoteQ reproduces Bash 5 ${var@Q}: '...' with each embedded quote written '\”,
// or $'...' when the value has control or non-printable content.
func bashQuoteQ(v string) string {
	if bashNeedsANSIC(v) {
		return bashANSIC(v)
	}
	return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
}

// cleanLine resolves carriage returns, drops terminal sequences and control characters,
// and repairs invalid UTF-8.
func cleanLine(raw string) string {
	line := strings.TrimRight(raw, "\r\n")
	if i := strings.LastIndex(line, "\r"); i >= 0 {
		line = line[i+1:]
	}
	line = ansi.ReplaceAllString(line, "")
	line = strings.ToValidUTF8(line, "\uFFFD")
	return strings.Map(func(c rune) rune {
		switch {
		case c == '\t':
			return ' '
		case c < 0x20 || c == 0x7f || (c >= 0x80 && c <= 0x9f):
			return -1
		}
		return c
	}, line)
}

// structuralLine is the one normalisation every classification uses (private-key markers,
// key-body fragments): terminal sequences and control characters are dropped, tabs become
// spaces and invalid UTF-8 is repaired, but carriage-return segments are all kept, so text a
// terminal would overwrite is still examined. cleanLine is only for what gets displayed.
func structuralLine(raw string) string {
	s, _ := structuralLineOffsets(raw)
	return s
}

// structuralLineOffsets also returns, for each byte of the result, the byte offset in raw it
// came from, so a position found in normalised text can select the raw suffix.
func structuralLineOffsets(raw string) (string, []int) {
	line := strings.TrimRight(raw, "\r\n")
	skips := ansi.FindAllStringIndex(line, -1)
	var b strings.Builder
	var offs []int
	put := func(s string, at int) {
		b.WriteString(s)
		for i := 0; i < len(s); i++ { // one offset per emitted byte, not per rune
			offs = append(offs, at)
		}
	}
	si := 0
	for i := 0; i < len(line); {
		for si < len(skips) && skips[si][1] <= i {
			si++
		}
		if si < len(skips) && i >= skips[si][0] {
			i = skips[si][1]
			continue
		}
		c, size := utf8.DecodeRuneInString(line[i:])
		switch {
		case c == utf8.RuneError && size == 1:
			put("\uFFFD", i)
		case c == '\t':
			put(" ", i)
		case c < 0x20 || c == 0x7f || (c >= 0x80 && c <= 0x9f):
		default:
			put(line[i:i+size], i)
		}
		i += size
	}
	return b.String(), offs
}

// rawOffset maps an end position in the normalised text back to raw.
func rawOffset(raw string, offs []int, pos int) int {
	if pos < len(offs) {
		return offs[pos]
	}
	return len(strings.TrimRight(raw, "\r\n"))
}

func (r *secretRedactor) line(raw string) (string, bool) {
	// Private key structure is read from the cleaned line before any known-value replacement,
	// so a known multi-line key's own delimiters can never hide the BEGIN of a different key.
	structure := structuralLine(raw)
	// Known secrets are removed from the raw text first (a secret may itself contain control
	// characters that cleaning would change); scrub removes them again after cleaning, which
	// catches a secret that terminal sequences had split.
	redacted := cleanLine(r.replaceKnown(strings.TrimRight(raw, "\r\n")))
	if r.inPEM {
		r.inPEM = pemOpenAfter(structure, true)
		return "", false
	}
	if loc := pemBegin.FindStringIndex(structure); loc != nil {
		r.inPEM = pemOpenAfter(structure[loc[0]:], true)
		// What precedes the key marker is ordinary output and gets the same redaction, taken
		// from the displayed line after known secrets were removed from the raw text, so a
		// secret with control characters in it is still found. A marker only the structural
		// reading sees (text a carriage return overwrote) leaves no prefix.
		prefix := ""
		if l2 := pemBegin.FindStringIndex(redacted); l2 != nil {
			prefix = redacted[:l2[0]]
		} else if display := cleanLine(raw); pemBegin.FindStringIndex(display) != nil {
			prefix = display[:pemBegin.FindStringIndex(display)[0]]
		}
		return r.scrub(strings.TrimRight(prefix, " ")) + "[redacted private key]", true
	}
	return r.scrub(redacted), true
}

// pemOpenAfter reports whether a private key block is still open once the line has been
// read: the last BEGIN or END delimiter on the line decides, so an END followed by a new
// BEGIN on the same line (adjacent keys) keeps the second key's body hidden.
func pemOpenAfter(line string, open bool) bool {
	lastBegin, lastEnd := -1, -1
	if all := pemBegin.FindAllStringIndex(line, -1); len(all) > 0 {
		lastBegin = all[len(all)-1][0]
	}
	if all := pemEnd.FindAllStringIndex(line, -1); len(all) > 0 {
		lastEnd = all[len(all)-1][0]
	}
	switch {
	case lastBegin < 0 && lastEnd < 0:
		return open
	case lastBegin > lastEnd:
		return true
	}
	return false
}

func (r *secretRedactor) replaceKnown(line string) string {
	for _, s := range r.secrets {
		line = strings.ReplaceAll(line, s, "[redacted]")
	}
	return line
}

// scrub applies the known-secret and pattern redaction and the per-line bound.
func (r *secretRedactor) scrub(line string) string {
	line = r.replaceKnown(line)
	for _, p := range secretPatterns {
		line = p.ReplaceAllString(line, "[redacted]")
	}
	if len(line) > summaryMaxLineBytes {
		line = strings.ToValidUTF8(line[:summaryMaxLineBytes], "") + " [line truncated]"
	}
	return line
}

// forStream gives each stream its own private-key state with the same known secrets, so an
// unterminated key block in one stream never swallows the other stream's output.
func (r *secretRedactor) forStream() *secretRedactor { return &secretRedactor{secrets: r.secrets} }

// tailLines streams a file through the redactor and returns its last n redacted lines.
// Only a file larger than summaryMaxScan is entered mid-way; then the partial first line
// and any leading lines made only of base64 characters (the possible remainder of a key block whose BEGIN
// line was not seen) are dropped.
func tailLines(path string, r *secretRedactor, n int) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	midFile := info.Size() > summaryMaxScan
	if midFile {
		if _, err := f.Seek(info.Size()-summaryMaxScan, io.SeekStart); err != nil {
			return nil, err
		}
	}
	br := bufio.NewReaderSize(f, 64*1024)
	var out []string
	first, leading, sawBegin := true, midFile, false
	for {
		raw, marker, err := readBoundedLine(br)
		if err != nil {
			break
		}
		if midFile && first {
			first = false
			continue
		}
		first = false
		if leading {
			if tailBodyFragment.MatchString(strings.TrimSpace(structuralLine(raw))) {
				continue
			}
			leading = false
		}
		if midFile && !sawBegin {
			// Entered mid-stream: an END with no BEGIN before it closes a key whose body was
			// already read, so everything retained so far may be key material.
			if cleaned := structuralLine(raw); pemBegin.MatchString(cleaned) {
				sawBegin = true
			} else if pemEnd.MatchString(cleaned) {
				out = nil
			}
		}
		line, keep := r.line(raw)
		// A key marker beyond the retained part of an over-long line still decides whether the
		// following lines are key body.
		switch marker {
		case markerBegin:
			r.inPEM = true
		case markerEnd:
			r.inPEM = false
		}
		if keep && line != "" {
			if len(out) == n {
				copy(out, out[1:])
				out[n-1] = line
			} else {
				out = append(out, line)
			}
		}
	}
	return out, nil
}

const (
	markerNone = iota
	markerBegin
	markerEnd
)

// readBoundedLine returns the first buffer of a line (the rest of an over-long line is not
// kept) and, for the dropped remainder, whether its last private-key marker was a BEGIN or an
// END. Markers split across buffers are found through a small overlap window.
func readBoundedLine(br *bufio.Reader) (string, int, error) {
	chunk, isPrefix, err := br.ReadLine()
	if err != nil {
		return "", markerNone, err
	}
	raw := string(chunk)
	marker := markerNone
	window := raw
	if len(window) > 1024 {
		window = window[len(window)-1024:]
	}
	for isPrefix {
		chunk, isPrefix, err = br.ReadLine()
		if err != nil {
			return raw, marker, nil
		}
		window = window + string(chunk)
		// Terminal sequences may split a marker's label, so look at it normalised.
		if m := lastMarker(structuralLine(window)); m != markerNone {
			marker = m
		}
		if len(window) > 1024 {
			window = window[len(window)-1024:]
		}
	}
	return raw, marker, nil
}

// lastMarker reports whether the final private-key marker in s is a BEGIN or an END.
func lastMarker(s string) int {
	begin, end := -1, -1
	if locs := pemBegin.FindAllStringIndex(s, -1); len(locs) > 0 {
		begin = locs[len(locs)-1][0]
	}
	if locs := pemEnd.FindAllStringIndex(s, -1); len(locs) > 0 {
		end = locs[len(locs)-1][0]
	}
	switch {
	case begin < 0 && end < 0:
		return markerNone
	case begin > end:
		return markerBegin
	}
	return markerEnd
}

// fence returns a code fence longer than any backtick run in the content.
func fence(lines []string) string {
	longest := 0
	for _, l := range lines {
		run := 0
		for _, c := range l {
			if c == '`' {
				run++
				if run > longest {
					longest = run
				}
			} else {
				run = 0
			}
		}
	}
	if longest < 3 {
		longest = 3
	} else {
		longest++
	}
	return strings.Repeat("`", longest)
}

// summaryScanLines is how many trailing lines per stream are searched for known errors.
const (
	summaryScanLines    = 2000
	summaryMaxKnown     = 5
	summaryMaxKnownLine = 200
)

// knownErrorPatterns is the allowlist: only text from a match to the end of its line can
// reach the summary, so output that matches none of these is never shown.
var knownErrorPatterns = []*regexp.Regexp{
	regexp.MustCompile(`ERROR \((?:SSHKit|Net|Errno|Kamal|Docker)::[A-Za-z0-9_:]+\):.*`),
	regexp.MustCompile(`docker: Error response from daemon:.*`),
	regexp.MustCompile(`Error response from daemon:.*`),
	regexp.MustCompile(`ERROR: failed to solve:.*`),
	regexp.MustCompile(`Health check against \S+ failed.*`),
	regexp.MustCompile(`Error: target failed to become healthy.*`),
	regexp.MustCompile(`Lock failed.*`),
	regexp.MustCompile(`Deploy lock already in place.*`),
	regexp.MustCompile(`The app version '[A-Za-z0-9._-]{1,128}' is not available as a container.*`),
}

// knownErrorLine returns the matched message of an (already redacted) line, capped.
func knownErrorLine(line string) (string, bool) {
	best := -1
	end := 0
	for _, p := range knownErrorPatterns {
		if loc := p.FindStringIndex(line); loc != nil && (best < 0 || loc[0] < best) {
			best, end = loc[0], loc[1]
		}
	}
	if best < 0 {
		return "", false
	}
	msg := strings.TrimSpace(line[best:end])
	if len(msg) > summaryMaxKnownLine {
		msg = strings.ToValidUTF8(msg[:summaryMaxKnownLine], "") + " [truncated]"
	}
	return msg, true
}

var summaryPhase = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

func formatDuration(seconds int) string {
	if seconds < 60 {
		return fmt.Sprintf("%ds", seconds)
	}
	if seconds < 3600 {
		return fmt.Sprintf("%dm %ds", seconds/60, seconds%60)
	}
	return fmt.Sprintf("%dh %dm", seconds/3600, seconds%3600/60)
}

func failureSummaryCommand(e *Env, args []string) error {
	f := newFlags("failure-summary")
	unit := f.String("unit", "", "")
	exit := f.Int("exit-code", 0, "")
	stdout := f.String("stdout", "", "")
	stderr := f.String("stderr", "", "")
	phase := f.String("phase", "", "")
	duration := f.Int("duration-seconds", -1, "")
	names := f.String("secret-names", "", "")
	if err := f.Parse(args); err != nil || f.NArg() != 0 || *unit == "" {
		return errors.New("usage: kamal-autodeploy failure-summary --unit ID --exit-code N [--phase NAME] [--duration-seconds N] --stdout FILE --stderr FILE")
	}
	if *exit == 0 {
		return nil
	}
	var environ []string
	if e.Environ != nil {
		environ = e.Environ()
	}
	var explicit []string
	for _, n := range strings.Split(*names, ",") {
		if n = strings.TrimSpace(n); n != "" {
			explicit = append(explicit, n)
		}
	}
	red := newSecretRedactor(environ, explicit...)
	var known []string
	readable := 0
	for _, path := range []string{*stdout, *stderr} {
		if path == "" {
			continue
		}
		lines, err := tailLines(path, red.forStream(), summaryScanLines)
		if err != nil {
			fmt.Fprintf(e.Out, "::notice::Kamal output unavailable for %s (%v)\n", oneLine(*unit), oneLine(err.Error()))
			continue
		}
		readable++
		for _, l := range lines {
			if msg, ok := knownErrorLine(l); ok && (len(known) == 0 || known[len(known)-1] != msg) {
				known = append(known, msg)
			}
		}
	}
	if len(known) > summaryMaxKnown {
		known = known[len(known)-summaryMaxKnown:]
	}
	var b strings.Builder
	name := strings.ReplaceAll(*unit, "`", "")
	if *exit < 0 {
		fmt.Fprintf(&b, "### Kamal was interrupted for `%s` (no exit status)\n\n", name)
	} else {
		fmt.Fprintf(&b, "### Kamal failed for `%s` (exit status %d)\n\n", name, *exit)
	}
	if summaryPhase.MatchString(*phase) {
		fmt.Fprintf(&b, "- Phase: %s\n", *phase)
	}
	if *exit >= 0 {
		fmt.Fprintf(&b, "- Exit status: %d\n", *exit)
	}
	if *duration >= 0 {
		fmt.Fprintf(&b, "- Duration: %s\n", formatDuration(*duration))
	}
	b.WriteString("\n")
	if len(known) > 0 {
		fc := fence(known)
		fmt.Fprintf(&b, "Known error messages from the output (matched lines only, secrets removed):\n\n%s text\n%s\n%s\n\n", fc, strings.Join(known, "\n"), fc)
	} else if readable == 0 {
		b.WriteString("No captured output was available.\n\n")
	} else {
		b.WriteString("No known Kamal or Docker error message was recognised in the output.\n\n")
	}
	b.WriteString("See the job log for full output.\n\n")
	return e.appendFile("GITHUB_STEP_SUMMARY", b.String())
}
