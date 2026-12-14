package bang

import (
	"path"
	"strings"
)

// Risk is the advisory risk level the analyzer assigns to a `!` command.
type Risk int

const (
	// RiskSafe means the analyzer found nothing worth flagging.
	RiskSafe Risk = iota
	// RiskWarning means the command is worth a second look.
	RiskWarning
	// RiskDangerous means the command is likely to destroy data or
	// escalate privileges.
	RiskDangerous
)

// String returns the lowercase name of the level.
func (r Risk) String() string {
	switch r {
	case RiskWarning:
		return "warning"
	case RiskDangerous:
		return "dangerous"
	default:
		return "safe"
	}
}

// Assessment is the analyzer's verdict for one command line.
type Assessment struct {
	// Level is the highest risk found.
	Level Risk
	// Reason is a short, user-facing explanation. It is empty when the
	// command is known safe.
	Reason string
}

// systemDirs are the roots of an operating system's own tree. Deleting,
// moving or overwriting them (or anything below them) is never routine.
// User homes are handled separately so a project path under /home stays
// unremarkable.
var systemDirs = []string{
	"/Applications", "/Library", "/System", "/bin", "/boot", "/dev",
	"/etc", "/lib", "/lib64", "/private/etc", "/private/var", "/proc",
	"/root", "/sbin", "/sys", "/usr", "/var",
}

// Assess classifies command for the bang mode warning strip.
//
// This is deliberately a token scan, not a shell parser: it must stay
// dependency-free, fast enough to run on every keystroke, and easy to
// reason about. It errs toward silence, because a warning the user
// learns to ignore is worse than no warning at all. The rules cover the
// common foot-guns: recursive removal, privilege escalation, raw device
// writes, downloads piped into a shell, recursive git clean, hard resets,
// force pushes, find -delete, world-writable chmod, and output redirection
// into a system path. The verdict is advisory only; the shell still receives
// exactly what the user typed.
//
// Known limits:
//   - quoted text is not interpreted, which keeps strings such as
//     git commit -m "rm -rf /" out of the verdict;
//   - command substitution inside quotes and backticks is not inspected;
//   - heredoc bodies are tokenized like commands, so a generated script
//     can be flagged;
//   - pipelines are only linked for downloader-to-shell patterns;
//   - aliases, functions and variables are not resolved;
//   - Windows roots get only a minimal check.
func Assess(command string) Assessment {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return Assessment{}
	}
	if isForkBomb(trimmed) {
		return Assessment{Level: RiskDangerous, Reason: "recursive fork bomb"}
	}

	tokens := tokenize(trimmed)
	segs := splitSegments(tokens)
	var best Assessment
	for i, seg := range segs {
		if a := assessSegment(seg, segs, i); a.Level > best.Level {
			best = a
		}
	}
	if a := assessRedirects(tokens); a.Level > best.Level {
		best = a
	}
	return best
}

// token is one word or control operator from a command line.
type token struct {
	text string
	op   bool
}

// tokenize splits command into words and operators without interpreting
// the shell. Quoted text stays inside its word, so a destructive string
// in an argument (echo "rm -rf /") is not mistaken for a command.
func tokenize(command string) []token {
	var (
		tokens []token
		word   strings.Builder
		inWord bool
	)
	flush := func() {
		if !inWord {
			return
		}
		tokens = append(tokens, token{text: word.String()})
		word.Reset()
		inWord = false
	}
	for i := 0; i < len(command); i++ {
		c := command[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r':
			flush()
		case c == '\n':
			flush()
			tokens = append(tokens, token{text: ";", op: true})
		case c == '\'':
			inWord = true
			for i++; i < len(command) && command[i] != '\''; i++ {
				word.WriteByte(command[i])
			}
		case c == '"':
			inWord = true
			for i++; i < len(command) && command[i] != '"'; i++ {
				if command[i] == '\\' && i+1 < len(command) &&
					strings.ContainsRune(`"\$`+"`", rune(command[i+1])) {
					i++
				}
				word.WriteByte(command[i])
			}
		case c == '\\':
			inWord = true
			if i+1 < len(command) {
				i++
				word.WriteByte(command[i])
			}
		case c == '#':
			if inWord {
				word.WriteByte(c)
				continue
			}
			// An unquoted comment runs to the end of the line. Leave
			// the newline for the next iteration to turn into ";".
			for i < len(command) && command[i] != '\n' {
				i++
			}
			i--
		case isOperatorByte(c):
			flush()
			start := i
			for i < len(command) && i-start < 4 && isOperatorByte(command[i]) {
				i++
			}
			tokens = append(tokens, token{text: command[start:i], op: true})
			i--
		default:
			// A leading digit run is a file descriptor when a
			// redirection follows, as in 2>/dev/null.
			if !inWord && c >= '0' && c <= '9' {
				j := i
				for j < len(command) && command[j] >= '0' && command[j] <= '9' {
					j++
				}
				if j < len(command) && (command[j] == '>' || command[j] == '<') {
					start := i
					i = j
					for i < len(command) && i-start < 4 && isOperatorByte(command[i]) {
						i++
					}
					tokens = append(tokens, token{text: command[start:i], op: true})
					i--
					continue
				}
			}
			inWord = true
			word.WriteByte(c)
		}
	}
	flush()
	return tokens
}

func isOperatorByte(c byte) bool {
	return strings.IndexByte("&|;()<>", c) >= 0
}

// segment is one simple command and the operator that follows it.
type segment struct {
	words []string
	sep   string
}

// splitSegments groups tokens into simple commands. Output redirections
// and their targets stay with the command they belong to.
func splitSegments(tokens []token) []segment {
	var (
		segs []segment
		cur  segment
	)
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if !t.op {
			cur.words = append(cur.words, t.text)
			continue
		}
		if isRedirection(t.text) {
			cur.words = append(cur.words, t.text)
			if i+1 < len(tokens) && !tokens[i+1].op {
				cur.words = append(cur.words, tokens[i+1].text)
				i++
			}
			continue
		}
		if len(cur.words) > 0 {
			cur.sep = t.text
			segs = append(segs, cur)
		}
		cur = segment{}
	}
	if len(cur.words) > 0 {
		segs = append(segs, cur)
	}
	return segs
}

// isRedirection reports whether an operator is a redirection rather than
// a command separator.
func isRedirection(op string) bool {
	return strings.ContainsAny(op, "<>")
}

// commandWords returns words with redirection operators and their
// targets removed, so the first word is the command that ran.
func commandWords(words []string) []string {
	out := make([]string, 0, len(words))
	for i := 0; i < len(words); i++ {
		if isRedirection(words[i]) {
			i++
			continue
		}
		out = append(out, words[i])
	}
	return out
}

// assessSegment classifies one simple command.
func assessSegment(seg segment, segs []segment, idx int) Assessment {
	name, args, wrapper := wrappedCommand(commandWords(seg.words))
	if name == "" {
		return Assessment{}
	}

	a := assessCommand(name, args)
	if a.Level == RiskDangerous {
		return a
	}
	// curl ... | sh and friends execute whatever the server sends.
	if isDownloader(name) && (seg.sep == "|" || seg.sep == "|&") && idx+1 < len(segs) {
		next, _, _ := wrappedCommand(commandWords(segs[idx+1].words))
		if isShell(next) {
			return Assessment{Level: RiskDangerous, Reason: "pipes a download into a shell"}
		}
	}
	if wrapper != "" {
		return Assessment{Level: RiskWarning, Reason: "runs with elevated privileges (" + wrapper + ")"}
	}
	return a
}

// wrappedCommand strips leading environment assignments and simple
// wrappers such as sudo, env, command, nohup, time, nice and xargs. It
// returns the effective command word, that command's arguments, and the
// privilege-granting wrapper, if any.
func wrappedCommand(words []string) (name string, args []string, wrapper string) {
	for i := 0; i < len(words); i++ {
		w := words[i]
		if isAssignment(w) {
			continue
		}
		switch commandName(w) {
		case "sudo", "doas":
			wrapper = commandName(w)
			i = skipWrapperArgs(words, i, "ugpCTUhrRt")
		case "env":
			i = skipEnvArgs(words, i)
		case "xargs":
			i = skipWrapperArgs(words, i, "nIPdELsaeE")
		case "nice":
			i = skipWrapperArgs(words, i, "n")
		case "stdbuf":
			i = skipWrapperArgs(words, i, "ioe")
		case "command", "builtin", "exec", "nohup", "time":
			i = skipWrapperArgs(words, i, "")
		default:
			return commandName(w), words[i+1:], wrapper
		}
	}
	return "", nil, wrapper
}

// skipWrapperArgs returns the index of the last option token belonging
// to the wrapper at words[i]. valueOpts lists short options that consume
// the following word, so `sudo -u root rm` still finds rm as the command.
func skipWrapperArgs(words []string, i int, valueOpts string) int {
	for i+1 < len(words) {
		next := words[i+1]
		if !strings.HasPrefix(next, "-") {
			return i
		}
		i++
		if next == "--" || strings.Contains(next, "=") {
			continue
		}
		if len(next) == 2 && strings.ContainsRune(valueOpts, rune(next[1])) &&
			i+1 < len(words) {
			i++
		}
	}
	return i
}

// skipEnvArgs skips env(1) options and NAME=value assignments.
func skipEnvArgs(words []string, i int) int {
	for i+1 < len(words) {
		next := words[i+1]
		if !strings.HasPrefix(next, "-") && !isAssignment(next) {
			return i
		}
		i++
		if next == "--" || strings.Contains(next, "=") {
			continue
		}
		if len(next) == 2 && strings.ContainsRune("uCSP", rune(next[1])) &&
			i+1 < len(words) {
			i++
		}
	}
	return i
}

// assessCommand applies the per-command rules.
func assessCommand(name string, args []string) Assessment {
	switch {
	case name == "rm":
		return assessRM(args)
	case name == "mv":
		return assessMV(args)
	case name == "dd":
		return assessDD(args)
	case strings.HasPrefix(name, "mkfs"):
		return Assessment{Level: RiskDangerous, Reason: "mkfs formats a filesystem"}
	case name == "chmod":
		return assessChmod(args)
	case name == "git":
		return assessGit(args)
	case name == "find":
		return assessFind(args)
	}
	return Assessment{}
}

// assessDD flags dd only when it writes to an output file. A plain
// `dd --version` or a read piped to stdout is not destructive on its own.
// Writing to a system/device path is dangerous; any other output target gets
// a warning because dd overwrites it in place.
func assessDD(args []string) Assessment {
	for _, arg := range args {
		target, ok := strings.CutPrefix(arg, "of=")
		if !ok {
			continue
		}
		if target == "" || isSafeRedirectTarget(target) {
			return Assessment{}
		}
		if isSystemPath(target) {
			return Assessment{Level: RiskDangerous, Reason: "dd writes raw data to a system path"}
		}
		return Assessment{Level: RiskWarning, Reason: "dd overwrites its output file"}
	}
	return Assessment{}
}

func assessRM(args []string) Assessment {
	long, short, targets := splitFlags(args)
	if len(targets) == 0 {
		return Assessment{}
	}
	for _, target := range targets {
		if isProtectedPath(target) {
			return Assessment{Level: RiskDangerous, Reason: "rm targets a system or home path"}
		}
	}
	if long["recursive"] || short['r'] || short['R'] {
		return Assessment{Level: RiskWarning, Reason: "rm -r deletes recursively"}
	}
	return Assessment{}
}

func assessMV(args []string) Assessment {
	_, _, paths := splitFlags(args)
	if len(paths) == 0 {
		return Assessment{}
	}
	for _, p := range paths {
		if isSystemPath(p) {
			return Assessment{Level: RiskDangerous, Reason: "mv touches a system path"}
		}
	}
	for _, p := range paths {
		if path.IsAbs(p) || isHomePath(p) {
			return Assessment{Level: RiskWarning, Reason: "mv with absolute paths"}
		}
	}
	return Assessment{}
}

func assessChmod(args []string) Assessment {
	long, short, positional := splitFlags(args)
	if len(positional) == 0 {
		return Assessment{}
	}
	recursive := long["recursive"] || short['R']
	mode := positional[0]
	targets := positional[1:]
	worldWritable := mode == "777" || mode == "0777" ||
		strings.Contains(mode, "o+w") || strings.Contains(mode, "a+w")
	if recursive && worldWritable {
		return Assessment{Level: RiskDangerous, Reason: "chmod -R 777 makes files world-writable"}
	}
	for _, t := range targets {
		if !isSystemPath(t) {
			continue
		}
		if recursive {
			return Assessment{Level: RiskDangerous, Reason: "chmod -R on a system path"}
		}
		return Assessment{Level: RiskWarning, Reason: "chmod on a system path"}
	}
	if worldWritable {
		return Assessment{Level: RiskWarning, Reason: "chmod 777 makes files world-writable"}
	}
	return Assessment{}
}

func assessGit(args []string) Assessment {
	sub, rest := gitSubcommand(args)
	switch sub {
	case "clean":
		return assessGitClean(rest)
	case "reset":
		return assessGitReset(rest)
	case "push":
		return assessGitPush(rest)
	}
	return Assessment{}
}

// gitSubcommand finds the git subcommand after any global git options.
// Options that consume a separate value are skipped so `git -C repo clean`
// still recognizes clean as the subcommand.
func gitSubcommand(args []string) (string, []string) {
	valueOpts := []string{
		"-C", "-c", "--git-dir", "--work-tree", "--namespace",
		"--super-prefix", "--config-env", "--exec-path", "--attr-source",
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			if i+1 < len(args) {
				return commandName(args[i+1]), args[i+2:]
			}
			return "", nil
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			name, _, hasValue := strings.Cut(arg, "=")
			if !hasValue {
				for _, opt := range valueOpts {
					if name == opt {
						i++
						break
					}
				}
			}
			continue
		}
		return commandName(arg), args[i+1:]
	}
	return "", nil
}

func assessGitClean(args []string) Assessment {
	long, short, _ := splitFlags(args)
	if long["dry-run"] || short['n'] {
		return Assessment{}
	}
	if !long["force"] && !short['f'] {
		return Assessment{}
	}
	if long["directories"] || long["ignored"] || short['d'] || short['x'] || short['X'] {
		return Assessment{Level: RiskDangerous, Reason: "git clean -fd/x removes untracked and ignored files"}
	}
	return Assessment{Level: RiskWarning, Reason: "git clean -f removes untracked files"}
}

func assessGitReset(args []string) Assessment {
	long, _, _ := splitFlags(args)
	if long["hard"] {
		return Assessment{Level: RiskDangerous, Reason: "git reset --hard discards uncommitted changes"}
	}
	return Assessment{}
}

func assessGitPush(args []string) Assessment {
	long, short, _ := splitFlags(args)
	switch {
	case long["force"] || short['f']:
		return Assessment{Level: RiskDangerous, Reason: "git push --force rewrites remote history"}
	case long["force-with-lease"]:
		return Assessment{Level: RiskDangerous, Reason: "git push --force-with-lease rewrites remote history"}
	}
	return Assessment{}
}

func assessFind(args []string) Assessment {
	for i, a := range args {
		switch a {
		case "-delete":
			return Assessment{Level: RiskDangerous, Reason: "find -delete removes every match"}
		case "-exec", "-execdir", "-ok", "-okdir":
			if i+1 < len(args) && commandName(args[i+1]) == "rm" {
				return Assessment{Level: RiskDangerous, Reason: "find -exec rm removes every match"}
			}
		}
	}
	return Assessment{}
}

// assessRedirects flags writing output into system or absolute paths.
func assessRedirects(tokens []token) Assessment {
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if !t.op || !isOutputRedirect(t.text) {
			continue
		}
		if i+1 >= len(tokens) || tokens[i+1].op {
			continue
		}
		target := tokens[i+1].text
		if isFDName(target) || isSafeRedirectTarget(target) {
			continue
		}
		if isSystemPath(target) {
			return Assessment{Level: RiskDangerous, Reason: "writes to a system path"}
		}
		if path.IsAbs(target) || isHomePath(target) {
			return Assessment{Level: RiskWarning, Reason: "writes outside the working directory"}
		}
	}
	return Assessment{}
}

// isOutputRedirect reports whether an operator writes to a file rather
// than duplicating a descriptor or reading input.
func isOutputRedirect(op string) bool {
	if !strings.Contains(op, ">") {
		return false
	}
	if strings.HasSuffix(op, ">&") || strings.HasSuffix(op, "<&") {
		return false
	}
	return !strings.HasPrefix(op, "<")
}

func isFDName(s string) bool {
	if s == "-" {
		return true
	}
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// isSafeRedirectTarget reports whether writing to p is routine scratch
// space rather than a place the user would miss.
func isSafeRedirectTarget(p string) bool {
	switch p {
	case "/dev/null", "/dev/stdout", "/dev/stderr", "NUL",
		"/tmp", "/var/tmp", "/private/tmp":
		return true
	}
	for _, prefix := range []string{
		"/dev/fd/", "/tmp/", "/var/tmp/", "/private/tmp/",
	} {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

// isForkBomb matches the classic recursive fork bomb, whatever the
// spacing. A function named ":" that pipes into itself is the signature.
func isForkBomb(command string) bool {
	compact := strings.Join(strings.Fields(command), "")
	return strings.Contains(compact, ":(){") && strings.Contains(compact, "};:")
}

// isDownloader reports whether name fetches remote content.
func isDownloader(name string) bool {
	return name == "curl" || name == "wget"
}

// isShell reports whether name runs shell code read from its input.
func isShell(name string) bool {
	switch name {
	case "sh", "bash", "zsh", "dash", "ksh", "mksh", "fish":
		return true
	}
	return false
}

// isAssignment reports whether w is a NAME=value environment assignment.
func isAssignment(w string) bool {
	name, _, ok := strings.Cut(w, "=")
	if !ok || name == "" {
		return false
	}
	for i, c := range name {
		switch {
		case c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
		case i > 0 && c >= '0' && c <= '9':
		default:
			return false
		}
	}
	return true
}

// commandName returns the executable name without a directory prefix.
func commandName(word string) string {
	return path.Base(strings.ReplaceAll(word, `\`, "/"))
}

// splitFlags separates long options, short option letters and positional
// arguments. Short option clusters such as -rf yield both letters.
func splitFlags(args []string) (long map[string]bool, short map[byte]bool, positional []string) {
	long = make(map[string]bool)
	short = make(map[byte]bool)
	endOfFlags := false
	for _, a := range args {
		switch {
		case endOfFlags:
			positional = append(positional, a)
		case a == "--":
			endOfFlags = true
		case strings.HasPrefix(a, "--"):
			name, _, _ := strings.Cut(a[2:], "=")
			long[name] = true
		case strings.HasPrefix(a, "-") && len(a) > 1:
			for i := 1; i < len(a); i++ {
				short[a[i]] = true
			}
		default:
			positional = append(positional, a)
		}
	}
	return long, short, positional
}

// isProtectedPath reports whether deleting p would take out system data,
// a home directory, or the working directory wholesale. A project below
// the home directory is ordinary working data, so it only earns the
// recursive-rm warning.
func isProtectedPath(p string) bool {
	switch p {
	case "/", "/*", ".", "..", "~", "~/", "$HOME", "$HOME/",
		"${HOME}", "${HOME}/", "*":
		return true
	}
	return isSystemPath(p)
}

// isSystemPath reports whether p names an operating system location.
func isSystemPath(p string) bool {
	if p == "" || p == "-" {
		return false
	}
	p = strings.ReplaceAll(p, `\`, "/")
	lower := strings.ToLower(p)

	// Windows drive roots and the directories Windows protects.
	if len(lower) >= 2 && lower[1] == ':' {
		rest := lower[2:]
		if rest == "" || rest == "/" {
			return true
		}
		for _, dir := range []string{"/windows", "/program files", "/programdata"} {
			if rest == dir || strings.HasPrefix(rest, dir+"/") {
				return true
			}
		}
		return false
	}

	if !strings.HasPrefix(p, "/") {
		return false
	}
	clean := strings.TrimSuffix(p, "/")
	if clean == "" {
		return true // The filesystem root itself.
	}
	// A user's home directory itself is protected, but a project below
	// it is ordinary working data.
	for _, root := range []string{"/home", "/Users"} {
		if clean == root {
			return true
		}
		if rest, ok := strings.CutPrefix(clean, root+"/"); ok &&
			!strings.Contains(rest, "/") {
			return true
		}
	}
	for _, dir := range systemDirs {
		if clean == dir || strings.HasPrefix(clean, dir+"/") {
			return true
		}
	}
	return false
}

// isHomePath reports whether p is written as the user's home directory.
func isHomePath(p string) bool {
	return p == "~" || strings.HasPrefix(p, "~/") ||
		p == "$HOME" || strings.HasPrefix(p, "$HOME/") ||
		p == "${HOME}" || strings.HasPrefix(p, "${HOME}/")
}
