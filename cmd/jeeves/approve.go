package main

import (
	"bufio"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/sys/unix"
)

// approve asks whether to go on, until the answer is one that is known. Just
// Enter and the end of the input mean no.
func (a app) approve(question string) (bool, error) {
	_, err := unix.IoctlGetTermios(int(a.stdin.Fd()), readTermios)
	if err != nil {
		return false, errors.New(
			"can't ask for approval without a terminal, and --yes isn't set")
	}
	lines := bufio.NewReader(a.stdin)
	for {
		fmt.Fprintf(a.stdout, "%s [y/N] ", question)
		answer, err := lines.ReadString('\n')
		// What was typed before the input ended doesn't count.
		if err != nil {
			answer = ""
		}
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "y", "yes":
			return true, nil
		case "", "n", "no":
			fmt.Fprintln(a.stdout, "nothing was changed")
			return false, nil
		}
		fmt.Fprintln(a.stdout, "answer yes or no")
	}
}
