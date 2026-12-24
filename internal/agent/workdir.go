package agent

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/google/uuid"
)

// Session scratch ownership (Exh-b81t).
//
// A crash leaves the session's private scratch directory under WorkRoot,
// including staged attachment bytes, outside the blob deletion queue. Each
// session directory name carries the owning server process's identity (pid and
// Linux process start ticks) so startup can reclaim directories whose owner is
// gone without touching another live server process's sessions.

type processOwner struct {
	pid   int
	start uint64
}

func currentProcessOwner() processOwner {
	pid := os.Getpid()
	start, _ := processStartTicks(pid)
	return processOwner{pid: pid, start: start}
}

func (o processOwner) suffix() string {
	return "~" + strconv.Itoa(o.pid) + "~" + strconv.FormatUint(o.start, 10)
}

func sessionWorkDirName(streamID string, owner processOwner) string {
	return streamID + owner.suffix()
}

func parseSessionWorkDirName(name string) (processOwner, bool, bool) {
	parts := strings.Split(name, "~")
	if len(parts) != 1 && len(parts) != 3 {
		return processOwner{}, false, false
	}
	if _, err := uuid.Parse(parts[0]); err != nil {
		return processOwner{}, false, false
	}
	if len(parts) == 1 {
		// A directory from an older binary carried no owner. Nothing can vouch
		// for it being live, so startup reclaims it.
		return processOwner{}, false, true
	}
	pid, err := strconv.Atoi(parts[1])
	if err != nil || pid <= 0 {
		return processOwner{}, false, false
	}
	start, err := strconv.ParseUint(parts[2], 10, 64)
	if err != nil {
		return processOwner{}, false, false
	}
	return processOwner{pid: pid, start: start}, true, true
}

func processStartTicks(pid int) (uint64, error) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, err
	}
	// Fields after the parenthesized command name begin at field 3. Field 22
	// is the process start time in clock ticks.
	end := strings.LastIndexByte(string(data), ')')
	if end < 0 || end+2 >= len(data) {
		return 0, errors.New("unsupported proc stat format")
	}
	fields := strings.Fields(string(data[end+2:]))
	if len(fields) <= 19 {
		return 0, errors.New("unsupported proc stat format")
	}
	start, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return 0, err
	}
	return start, nil
}

func processOwnerAlive(owner processOwner) bool {
	if owner.pid <= 0 {
		return false
	}
	if owner.start != 0 {
		start, err := processStartTicks(owner.pid)
		if err == nil {
			return start == owner.start
		}
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, fs.ErrNotExist) {
			return false
		}
		// /proc may be hidden by the host; fall back to signal liveness.
	}
	process, err := os.FindProcess(owner.pid)
	if err != nil {
		return false
	}
	err = process.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, syscall.EPERM)
}

// ReclaimAbandonedScratch removes session scratch directories left behind by
// a dead server process. It is exported so server startup can reclaim them
// even when Pi is absent and agent.New is never called.
func ReclaimAbandonedScratch(workRoot string) {
	reclaimAbandonedWorkDirs(workRoot)
}

// reclaimAbandonedWorkDirs removes session scratch directories left by a
// server process that is no longer alive. Live processes' directories are
// preserved by the owner encoded in their names.
func reclaimAbandonedWorkDirs(workRoot string) {
	entries, err := os.ReadDir(workRoot)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		owner, hasOwner, ok := parseSessionWorkDirName(entry.Name())
		if !ok {
			continue
		}
		if hasOwner && processOwnerAlive(owner) {
			continue
		}
		path := filepath.Join(workRoot, entry.Name())
		if err := os.RemoveAll(path); err != nil {
			slog.Warn("reclaim abandoned agent scratch directory",
				slog.String("dir", entry.Name()), slog.String("err", err.Error()))
		}
	}
}
