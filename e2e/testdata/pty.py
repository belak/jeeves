"""Runs a command in a terminal and types lines into it.

If MEANWHILE is set, that shell command runs first, once a review is shown, with
the command's ID in JEEVES_PID. Parts of the answers that are split by \x1c are
each typed once one more question is shown. After the part numbered SIGNAL_AT,
the shell command SIGNAL runs. A command that a signal killed exits
with 200 plus its number.
"""

import os
import pty
import subprocess
import sys

PROMPTS = (b"[y/N]", b"[Y/n]", b"[Y/n/e]")


def main() -> int:
    answers, *command = sys.argv[1:]
    pid, terminal = pty.fork()
    if pid == 0:
        os.execvp(command[0], command)
    meanwhile = os.environ.get("MEANWHILE")
    parts = answers.split("\x1c")
    waiting = bool(meanwhile) or len(parts) > 1
    if not waiting:
        os.write(terminal, answers.encode())
        parts = []
    seen = b""
    sent = 0
    while True:
        try:
            output = os.read(terminal, 4096)
        except OSError:  # Linux's way to say the command is done
            break
        if not output:
            break
        sys.stdout.buffer.write(output)
        seen += output
        if sent < len(parts) and sum(seen.count(p) for p in PROMPTS) > sent:
            if meanwhile:
                env = {**os.environ, "JEEVES_PID": str(pid)}
                subprocess.run(["sh", "-c", meanwhile], check=True, env=env)
                meanwhile = None
            os.write(terminal, parts[sent].encode())
            sent += 1
            if os.environ.get("SIGNAL_AT") == str(sent):
                env = {**os.environ, "JEEVES_PID": str(pid)}
                signal = os.environ["SIGNAL"]
                subprocess.run(["sh", "-c", signal], check=True, env=env)
    sys.stdout.flush()
    status = os.waitstatus_to_exitcode(os.waitpid(pid, 0)[1])
    return status if status >= 0 else 200 - status


sys.exit(main())
