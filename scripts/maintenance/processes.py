"""Exercise the packaged Linux daemon and independent client processes over actual IPC."""
import json
from pathlib import Path
import subprocess
import tempfile
import time


def main():
    platform = subprocess.check_output(["go", "env", "GOHOSTOS", "GOHOSTARCH"],
                                       cwd="cli", text=True).split()
    if platform[0] != "linux":
        raise SystemExit("Run the local release suite on Linux")
    binary = Path("cli/.build/tailshare-" + "-".join(platform)).resolve()
    with tempfile.TemporaryDirectory(dir="/tmp", prefix="ts-") as tmp:
        # An empty environment prevents contact with the logged-in user's daemon.
        env = {key: f"{tmp}/{key}" for key in
               ("HOME", "XDG_STATE_HOME", "XDG_CONFIG_HOME", "XDG_RUNTIME_DIR")}
        for directory in env.values():
            Path(directory).mkdir(mode=0o700)
        socket = Path(env["XDG_RUNTIME_DIR"]) / "tailshare/control.sock"
        with subprocess.Popen([binary, "daemon"], cwd=tmp, env=env) as daemon:
            try:
                deadline = time.monotonic() + 10
                while not socket.is_socket():
                    if daemon.poll() is not None or time.monotonic() > deadline:
                        raise RuntimeError("Isolated daemon did not start")
                    time.sleep(0.05)
                for action in ("list", "transfers"):
                    raw = subprocess.check_output([binary, action, "--json"], env=env,
                                                  cwd=tmp, timeout=10)
                    if json.loads(raw) != {}:
                        raise ValueError("Expected an empty disposable daemon")
            finally:
                daemon.terminate()
                try:
                    daemon.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    daemon.kill()
                    raise
            if daemon.returncode != 0 or socket.exists():
                raise RuntimeError("Daemon shutdown failed")
    print("Daemon startup, CLI requests and clean shutdown passed")


if __name__ == "__main__":
    main()
