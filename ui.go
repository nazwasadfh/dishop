package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"golang.org/x/term"
)

// colorOn is true when stdout is a terminal and the user did not opt out of colors.
var colorOn = term.IsTerminal(int(os.Stdout.Fd())) && os.Getenv("NO_COLOR") == ""

func paint(code, s string) string {
	if !colorOn {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func bold(s string) string   { return paint("1", s) }
func dim(s string) string    { return paint("2", s) }
func green(s string) string  { return paint("32", s) }
func yellow(s string) string { return paint("33", s) }

// step prints the heading of a new phase.
func step(format string, a ...any) {
	fmt.Printf("%s %s\n", paint("1;36", "::"), bold(fmt.Sprintf(format, a...)))
}

// info prints an indented detail line.
func info(format string, a ...any) {
	fmt.Printf("   %s\n", fmt.Sprintf(format, a...))
}

func warn(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "%s %s\n", paint("1;33", "warning:"), fmt.Sprintf(format, a...))
}

func fail(msg string) {
	fmt.Fprintf(os.Stderr, "%s %s\n", paint("1;31", "error:"), msg)
}

// prompter asks yes/no questions. With yes set it answers every question
// with its default and only prints what it decided.
type prompter struct {
	yes bool
	in  *bufio.Reader
}

func newPrompter(yes bool) *prompter {
	return &prompter{yes: yes, in: bufio.NewReader(os.Stdin)}
}

// ask asks a yes/no question. When list is not nil the user can also answer
// "l" to print the details before deciding.
func (p *prompter) ask(question string, def bool, list func()) bool {
	opts := "y/N"
	if def {
		opts = "Y/n"
	}
	if list != nil {
		opts += "/l"
	}
	mark := paint("1;34", "?")
	if p.yes {
		ans := "no"
		if def {
			ans = "yes"
		}
		fmt.Printf("%s %s [%s] %s\n", mark, question, opts, dim(ans))
		return def
	}
	for {
		fmt.Printf("%s %s [%s] ", mark, question, opts)
		line, err := p.in.ReadString('\n')
		if err != nil && line == "" {
			fmt.Println()
			return false
		}
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "":
			return def
		case "y", "yes":
			return true
		case "n", "no":
			return false
		case "l", "list":
			if list != nil {
				list()
				continue
			}
		case "q", "quit":
			fmt.Println("aborted")
			os.Exit(130)
		}
		hint := "   answer y (yes), n (no)"
		if list != nil {
			hint += ", l (list)"
		}
		fmt.Println(hint + " or q (quit)")
	}
}

// askItem asks about one item of a series. Besides y and n the user can
// answer a (yes to this and all remaining) or s (no to this and all
// remaining); sticky is then 1 or 2. The default answer is no.
func (p *prompter) askItem(question string) (keep bool, sticky int) {
	mark := paint("1;34", "?")
	if p.yes {
		fmt.Printf("%s %s [y/N/a/s] %s\n", mark, question, dim("no"))
		return false, 0
	}
	for {
		fmt.Printf("%s %s [y/N/a/s] ", mark, question)
		line, err := p.in.ReadString('\n')
		if err != nil && line == "" {
			fmt.Println()
			return false, 2
		}
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "", "n", "no":
			return false, 0
		case "y", "yes":
			return true, 0
		case "a", "all":
			return true, 1
		case "s", "skip":
			return false, 2
		case "q", "quit":
			fmt.Println("aborted")
			os.Exit(130)
		}
		fmt.Println("   answer y (restore), n (skip), a (restore all remaining), s (skip all remaining) or q (quit)")
	}
}

// readPassphrase reads a passphrase from DISHOP_PASSPHRASE or the terminal.
// With confirm set the user has to type it twice.
func readPassphrase(confirm bool) (string, error) {
	if v := os.Getenv("DISHOP_PASSPHRASE"); v != "" {
		return v, nil
	}
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return "", errors.New("no terminal to read the passphrase from; set DISHOP_PASSPHRASE")
	}
	defer tty.Close()

	read := func(prompt string) (string, error) {
		fmt.Fprint(tty, prompt)
		b, err := term.ReadPassword(int(tty.Fd()))
		fmt.Fprintln(tty)
		return string(b), err
	}
	for {
		p1, err := read("Passphrase: ")
		if err != nil {
			return "", err
		}
		if p1 == "" {
			if !confirm {
				return "", errors.New("empty passphrase")
			}
			fmt.Fprintln(tty, "The passphrase must not be empty.")
			continue
		}
		if !confirm {
			return p1, nil
		}
		if len(p1) < 8 {
			fmt.Fprintln(tty, "Note: this .hop holds your keys and saved passwords; a longer passphrase is recommended.")
		}
		p2, err := read("Repeat passphrase: ")
		if err != nil {
			return "", err
		}
		if p1 == p2 {
			return p1, nil
		}
		fmt.Fprintln(tty, "The passphrases do not match, try again.")
	}
}

// humanSize formats a byte count, e.g. 1.5 MiB.
func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// parseSize parses sizes such as 100M, 1.5G, 512k or a plain byte count.
func parseSize(s string) (int64, error) {
	t := strings.ToUpper(strings.TrimSpace(s))
	t = strings.TrimSuffix(strings.TrimSuffix(t, "B"), "I")
	mult := 1.0
	if t != "" {
		switch t[len(t)-1] {
		case 'K':
			mult = 1 << 10
		case 'M':
			mult = 1 << 20
		case 'G':
			mult = 1 << 30
		case 'T':
			mult = 1 << 40
		}
		if mult != 1 {
			t = t[:len(t)-1]
		}
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
	if err != nil || f < 0 {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	return int64(f * mult), nil
}

// printWrapped prints items separated by spaces, wrapped to the terminal width.
func printWrapped(items []string) {
	width := 100
	if w, _, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w > 20 {
		width = w
	}
	const indent = "     "
	line := indent
	for _, it := range items {
		if len(line)+len(it)+1 > width && line != indent {
			fmt.Println(line)
			line = indent
		}
		if line != indent {
			line += " "
		}
		line += it
	}
	if line != indent {
		fmt.Println(line)
	}
}

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}
