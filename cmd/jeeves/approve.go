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

// answer is what a question can be answered with.
type answer int

const (
	no answer = iota
	yes
	editIt
)

// decide asks until the answer is one that is known. Just Enter means
// byDefault, and the end of the input means no. Only a question whose choices
// have an "e" can be answered with edit.
func (a *app) decide(question, choices string, byDefault answer) answer {
	editable := strings.Contains(choices, "e")
	for {
		fmt.Fprintf(a.stdout, "%s %s ", question, choices)
		text, ok := a.readLine()
		switch strings.ToLower(text) {
		case "":
			if ok {
				return byDefault
			}
			return no
		case "y", "yes":
			return yes
		case "n", "no":
			return no
		case "e", "edit":
			if editable {
				return editIt
			}
		}
		if editable {
			fmt.Fprintln(a.stdout, "answer yes, no, or edit")
		} else {
			fmt.Fprintln(a.stdout, "answer yes or no")
		}
	}
}

var errNoTerminal = errors.New(
	"can't ask for approval without a terminal, and --yes isn't set")

// approve asks whether to go on.
func (a *app) approve(question string, byDefault bool) (bool, error) {
	if !a.isTerminal() {
		return false, errNoTerminal
	}
	choices, otherwise := "[y/N]", no
	if byDefault {
		choices, otherwise = "[Y/n]", yes
	}
	agreed := a.decide(question, choices, otherwise) == yes
	if !agreed {
		fmt.Fprintln(a.stdout, "nothing was changed")
	}
	return agreed, nil
}
