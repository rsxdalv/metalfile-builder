package main

import (
	"errors"
	"io"
	"os"
	"path"
	"strings"
	"syscall"

	"metalfile-mcp/internal/jsval"
)

// File access that fails with the messages Node's fs gives.

type errnoText struct{ code, text string }

// libuv's names and descriptions, as Node 22 on Linux reports them.
var errnos = map[syscall.Errno]errnoText{
	1: {"EPERM", "operation not permitted"}, 2: {"ENOENT", "no such file or directory"},
	3: {"ESRCH", "no such process"}, 4: {"EINTR", "interrupted system call"}, 5: {"EIO", "i/o error"},
	6: {"ENXIO", "no such device or address"}, 7: {"E2BIG", "argument list too long"}, 8: {"ENOEXEC", "exec format error"},
	9: {"EBADF", "bad file descriptor"}, 11: {"EAGAIN", "resource temporarily unavailable"},
	12: {"ENOMEM", "not enough memory"}, 13: {"EACCES", "permission denied"}, 14: {"EFAULT", "bad address in system call argument"},
	16: {"EBUSY", "resource busy or locked"}, 17: {"EEXIST", "file already exists"},
	18: {"EXDEV", "cross-device link not permitted"}, 19: {"ENODEV", "no such device"}, 20: {"ENOTDIR", "not a directory"},
	21: {"EISDIR", "illegal operation on a directory"}, 22: {"EINVAL", "invalid argument"}, 23: {"ENFILE", "file table overflow"},
	24: {"EMFILE", "too many open files"}, 25: {"ENOTTY", "inappropriate ioctl for device"}, 26: {"ETXTBSY", "text file is busy"},
	27: {"EFBIG", "file too large"}, 28: {"ENOSPC", "no space left on device"}, 29: {"ESPIPE", "invalid seek"},
	30: {"EROFS", "read-only file system"}, 31: {"EMLINK", "too many links"}, 32: {"EPIPE", "broken pipe"},
	36: {"ENAMETOOLONG", "name too long"}, 39: {"ENOTEMPTY", "directory not empty"},
	40: {"ELOOP", "too many symbolic links encountered"}, 75: {"EOVERFLOW", "value too large for defined data type"},
}

// fsError is Node's "CODE: description, syscall 'path'". An empty path is left out.
func fsError(err error, call, file string) error {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return err
	}
	e, ok := errnos[errno]
	if !ok {
		e = errnoText{"UNKNOWN", "unknown error"}
	}
	msg := e.code + ": " + e.text + ", " + call
	if file != "" {
		msg += " '" + jsval.WellFormed(file) + "'"
	}
	return errors.New(msg)
}

// nulError is Node's refusal of a path with a null byte.
func nulError(file string) error {
	if !strings.Contains(file, "\x00") {
		return nil
	}
	quote := "'"
	if strings.Contains(file, "'") {
		if !strings.Contains(file, `"`) {
			quote = `"`
		} else if !strings.Contains(file, "`") {
			quote = "`"
		}
	}
	// util.inspect escapes like JSON.stringify, but with \x for control characters.
	escaped := strings.TrimSuffix(strings.TrimPrefix(jsval.Quote(file), `"`), `"`)
	var sb strings.Builder
	sb.WriteString(quote)
	for i := 0; i < len(escaped); i++ {
		switch {
		case escaped[i] == '\\' && i+1 < len(escaped):
			switch next := escaped[i+1]; {
			case next == '"':
				sb.WriteByte('"')
			case next == 'u' && strings.HasPrefix(escaped[i+2:], "00"):
				sb.WriteString(`\x` + strings.ToUpper(escaped[i+4:i+6]))
				i += 4
			default:
				sb.WriteString(escaped[i : i+2])
			}
			i++
		case escaped[i] == 0x7f:
			sb.WriteString(`\x7F`)
		case string(escaped[i]) == quote:
			sb.WriteString(`\` + quote)
		default:
			sb.WriteByte(escaped[i])
		}
	}
	sb.WriteString(quote)
	shown := jsval.ToUTF16(sb.String())
	text := sb.String()
	if len(shown) > 128 {
		text = jsval.FromUTF16(shown[:128]) + "..."
	}
	return errors.New("The argument 'path' must be a string, Uint8Array, or URL without null bytes. Received " + text)
}

// resolvePath is path.resolve(process.cwd(), p).
func resolvePath(p string) (string, error) {
	cwd, err := syscall.Getwd() // the real path, unlike os.Getwd
	if err != nil {
		return "", fsError(err, "uv_cwd", "")
	}
	if !strings.HasPrefix(p, "/") {
		p = cwd + "/" + p
	}
	return path.Clean(p), nil
}

func readFile(file string) (string, error) {
	if err := nulError(file); err != nil {
		return "", err
	}
	name := jsval.WellFormed(file)
	f, err := os.Open(name)
	if err != nil {
		return "", fsError(err, "open", file)
	}
	defer f.Close()
	var data []byte
	buf := make([]byte, 64*1024)
	for {
		n, err := f.Read(buf)
		data = append(data, buf[:n]...)
		if n == 0 || err != nil {
			if err != nil && err != io.EOF {
				return "", fsError(err, "read", "")
			}
			return jsval.DecodeUTF8(data), nil
		}
		if len(data) > maxFileSize {
			return "", errors.New("Cannot create a string longer than 0x1fffffe8 characters")
		}
	}
}

// maxFileSize is the longest string Node can hold. It also stops a device such
// as /dev/zero from using up all memory.
const maxFileSize = 0x1fffffe8

func exists(file string) bool {
	return nulError(file) == nil && syscall.Access(jsval.WellFormed(file), 0) == nil
}

// errNoReply marks a request the Node server never answers.
var errNoReply = errors.New("no reply")

// mkdirAll is Node's fs.mkdir(dir, {recursive: true}).
func mkdirAll(dir string) error {
	if err := nulError(dir); err != nil {
		return err
	}
	stack := []string{dir}
	made := map[string]bool{}
	for len(stack) > 0 {
		p := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		name := jsval.WellFormed(p)
		err := syscall.Mkdir(name, 0o777)
		switch err {
		case nil:
			made[p] = true
		case syscall.EACCES, syscall.ENOSPC, syscall.ENOTDIR, syscall.EPERM:
			return fsError(err, "mkdir", p)
		case syscall.ENOENT:
			parent := path.Dir(p)
			if parent == p {
				return fsError(syscall.EEXIST, "mkdir", p)
			}
			// The parent is there and mkdir still says it is not (as in /proc).
			// Node retries forever and never replies.
			if made[parent] {
				return errNoReply
			}
			stack = append(stack, p, parent)
		default:
			var st syscall.Stat_t
			statErr := syscall.Stat(name, &st)
			if statErr != nil || st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
				switch {
				case err == syscall.EEXIST && len(stack) > 0:
					return fsError(syscall.ENOTDIR, "mkdir", p)
				case statErr != nil:
					return fsError(statErr, "mkdir", p)
				}
				return fsError(syscall.EEXIST, "mkdir", p)
			}
			made[p] = true
		}
	}
	return nil
}

// writeFile creates the parent directories and writes text to file.
func writeFile(file, text string) error {
	if err := mkdirAll(path.Dir(file)); err != nil {
		return err
	}
	if err := nulError(file); err != nil {
		return err
	}
	f, err := os.OpenFile(jsval.WellFormed(file), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o666)
	if err != nil {
		return fsError(err, "open", file)
	}
	_, err = f.WriteString(jsval.WellFormed(text))
	if closeErr := f.Close(); err == nil && closeErr != nil {
		return fsError(closeErr, "close", "")
	}
	if err != nil {
		return fsError(err, "write", "")
	}
	return nil
}
