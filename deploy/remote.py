#!/usr/bin/env python3
"""remote.py runs commands and uploads files on the deployment host over SSH/SFTP (paramiko).

Credentials come from environment variables (SSH_HOST, SSH_PORT, SSH_USER, SSH_PASS) so no
secrets are stored in the repository. Subcommands:
  exec                 read a shell script from stdin and run it on the host
  put <local> <remote> upload one file
  putdir <local> <remote> recursively upload a directory (existing remote files are overwritten)
"""

import os
import posixpath
import stat
import sys

import paramiko


def connect():
    """Opens an SSH client using the credentials in the environment, retrying transient banner errors."""
    import time

    host = os.environ["SSH_HOST"]
    port = int(os.environ.get("SSH_PORT", "22"))
    user = os.environ["SSH_USER"]
    password = os.environ["SSH_PASS"]
    last_error = None
    for attempt in range(4):
        client = paramiko.SSHClient()
        client.set_missing_host_key_policy(paramiko.AutoAddPolicy())
        try:
            client.connect(host, port=port, username=user, password=password, timeout=25, banner_timeout=25, auth_timeout=25)
            return client
        except Exception as error:  # retry rate-limited or dropped SSH handshakes
            last_error = error
            try:
                client.close()
            except Exception:
                pass
            time.sleep(3 * (attempt + 1))
    raise last_error


def run_exec(client, script):
    """Runs the script through bash -s so multi-line commands arrive verbatim on stdin."""
    # Normalize Windows CRLF so trailing carriage returns never stick to command arguments.
    script = script.replace("\r\n", "\n").replace("\r", "\n")
    stdin, stdout, stderr = client.exec_command("bash -s", timeout=600)
    stdin.write(script.encode("utf-8"))
    stdin.flush()
    stdin.channel.shutdown_write()
    out = stdout.read().decode("utf-8", errors="replace")
    err = stderr.read().decode("utf-8", errors="replace")
    code = stdout.channel.recv_exit_status()
    if out:
        sys.stdout.write(out)
    if err:
        sys.stderr.write(err)
    return code


def ensure_remote_dir(sftp, remote_dir):
    """Creates remote_dir recursively on the SFTP server."""
    parts = remote_dir.strip("/").split("/")
    current = ""
    for part in parts:
        current = f"{current}/{part}" if current else f"/{part}"
        if current == "/":
            current = "/"
            continue
        try:
            sftp.stat(current)
        except IOError:
            sftp.mkdir(current)


def put_file(sftp, local, remote):
    """Uploads one file, creating parent directories as needed."""
    ensure_remote_dir(sftp, posixpath.dirname(remote))
    sftp.put(local, remote)


def put_dir(sftp, local_dir, remote_dir):
    """Recursively uploads local_dir into remote_dir."""
    ensure_remote_dir(sftp, remote_dir)
    for name in os.listdir(local_dir):
        local_path = os.path.join(local_dir, name)
        remote_path = posixpath.join(remote_dir, name)
        if os.path.isdir(local_path):
            put_dir(sftp, local_path, remote_path)
        elif os.path.isfile(local_path):
            put_file(sftp, local_path, remote_path)


def main():
    if len(sys.argv) < 2:
        print(__doc__)
        return 2
    action = sys.argv[1]
    client = connect()
    try:
        if action == "exec":
            script = sys.stdin.buffer.read().decode("utf-8")
            return run_exec(client, script)
        with client.open_sftp() as sftp:
            if action == "put" and len(sys.argv) == 4:
                put_file(sftp, sys.argv[2], sys.argv[3])
                print(f"uploaded {sys.argv[2]} -> {sys.argv[3]}")
            elif action == "putdir" and len(sys.argv) == 4:
                put_dir(sftp, sys.argv[2], sys.argv[3])
                print(f"uploaded dir {sys.argv[2]} -> {sys.argv[3]}")
            else:
                print(__doc__)
                return 2
        return 0
    finally:
        client.close()


if __name__ == "__main__":
    sys.exit(main())
