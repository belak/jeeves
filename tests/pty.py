"""Runs a command in a terminal and types lines into it.

If MEANWHILE is set, that shell command runs first, once a review is shown.
"""

import os
import pty
import subprocess
import sys


def main() -> int:
    answers, *command = sys.argv[1:]
    pid, terminal = pty.fork()
    if pid == 0:
        os.execvp(command[0], command)
    meanwhile = os.environ.get("MEANWHILE")
    if not meanwhile:
        os.write(terminal, answers.encode())
    seen = b""
    while True:
        try:
            output = os.read(terminal, 4096)
        except OSError:  # Linux's way to say the command is done
            break
        if not output:
            break
        sys.stdout.buffer.write(output)
        seen += output
        if meanwhile and (b"[y/N" in seen or b"[Y/n/e" in seen):
            subprocess.run(["sh", "-c", meanwhile], check=True)
            meanwhile = None
            os.write(terminal, answers.encode())
    sys.stdout.flush()
    return os.waitstatus_to_exitcode(os.waitpid(pid, 0)[1])


sys.exit(main())
