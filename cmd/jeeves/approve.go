package main

import (
	"bufio"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/sys/unix"
)

// isTerminal says whether there is someone to ask.
func (a *app) isTerminal() bool {
	_, err := unix.IoctlGetTermios(int(a.stdin.Fd()), readTermios)
	return err == nil
}

// readLine reads one line. It returns false if the input ended, and what was
// typed before that doesn't count.
func (a *app) readLine() (string, bool) {
	if a.lines == nil {
		a.lines = bufio.NewReader(a.stdin)
	}
	line, err := a.lines.ReadString('\n')
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(line), true
}

// approve asks whether to go on, until the answer is one that is known. Just
// Enter means byDefault, and the end of the input means no.
func (a *app) approve(question string, byDefault bool) (bool, error) {
	if !a.isTerminal() {
		return false, errors.New(
			"can't ask for approval without a terminal, and --yes isn't set")
	}
	choices := "[y/N]"
	if byDefault {
		choices = "[Y/n]"
	}
	for {
		fmt.Fprintf(a.stdout, "%s %s ", question, choices)
		answer, ok := a.readLine()
		if ok && answer == "" && byDefault {
			return true, nil
		}
		switch strings.ToLower(answer) {
		case "y", "yes":
			return true, nil
		case "", "n", "no":
			fmt.Fprintln(a.stdout, "nothing was changed")
			return false, nil
		}
		fmt.Fprintln(a.stdout, "answer yes or no")
	}
}
