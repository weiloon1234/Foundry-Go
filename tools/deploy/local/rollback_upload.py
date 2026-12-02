"""Fixed SSH program for one historical archive transfer. Runs as the login account."""
import os
import shutil
import stat
import sys
import tempfile


def identity(info):
    return f"{info.st_dev}:{info.st_ino}"


def receipt(info):
    return f"{identity(info)}:{info.st_ctime_ns}"


def main(path, reserved, action, *args):
    directory = os.open(path, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        info = os.fstat(directory)
        directory_id = reserved.rsplit(":", 1)[0]
        if identity(info) != directory_id or info.st_uid != os.geteuid() or stat.S_IMODE(info.st_mode) != 0o700:
            return 1
        if (action == "upload" or args == ("",)) and receipt(info) != reserved:
            return 1
        name = "app.tar.gz"
        if action == "upload":
            fd = os.open(name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=directory)
            with os.fdopen(fd, "wb") as output:
                shutil.copyfileobj(sys.stdin.buffer, output)
                output.flush()
                print(receipt(os.fstat(fd)))
            return 0
        if action != "cleanup" or len(args) != 1:
            return 1
        # The 0700 directory has one writer. Receipts catch earlier replacements,
        # but checking a name and removing it are separate filesystem operations.
        if args[0]:
            info = os.stat(name, dir_fd=directory, follow_symlinks=False)
            if not stat.S_ISREG(info.st_mode) or receipt(info) != args[0]:
                return 1
            os.unlink(name, dir_fd=directory)
        # An interrupted transfer with no receipt may only release an empty reservation.
        if identity(os.lstat(path)) != directory_id:
            return 1
        os.rmdir(path)
        return 0
    finally:
        os.close(directory)


if __name__ == "__main__":
    if sys.argv[1] == "reserve":
        path = tempfile.mkdtemp(prefix=sys.argv[2] + ".", dir="/tmp")
        print(path, receipt(os.lstat(path)))
        sys.exit(0)
    sys.exit(main(*sys.argv[1:]))
