"""Runs a command in a terminal and types lines into it."""

import os
import pty
import sys


def main() -> int:
    answers, *command = sys.argv[1:]
    pid, terminal = pty.fork()
    if pid == 0:
        os.execvp(command[0], command)
    os.write(terminal, answers.encode())
    while True:
        try:
            output = os.read(terminal, 4096)
        except OSError:  # Linux's way to say the command is done
            break
        if not output:
            break
        sys.stdout.buffer.write(output)
    sys.stdout.flush()
    return os.waitstatus_to_exitcode(os.waitpid(pid, 0)[1])


sys.exit(main())
