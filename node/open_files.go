package node

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/lunfardo314/proxima/util/diskusage"
)

const (
	openFilesCheckPeriod = 15 * time.Second
	openFilesWarnPeriod  = time.Hour
	// openFilesReserve is how many open files and memory mappings must stay free for the node to run:
	// enough for the largest compactions of all databases at once, and for closing them. Badger
	// loses data, without an error, when a compaction cannot create one of its tables.
	openFilesReserve = 2000
	// free space on the disk of the databases, in GB
	diskSpaceWarnGB = 10
	diskSpaceStopGB = 2
)

const (
	raiseOpenFilesHint = "raise the limit of open files of the process (LimitNOFILE in the systemd unit, 'ulimit -Hn' in a shell); 1048576 is recommended"
	raiseMappingsHint  = "raise the limit of memory mappings of the system (sysctl vm.max_map_count); 1048576 is recommended"
)

// startOpenFilesWatch warns when the node comes close to its limit of open files or of memory
// mappings, and stops it before the databases run out of them. Badger keeps every table file open
// and mapped, so a transaction store which is not purged keeps coming closer to both. Does nothing
// where the system does not tell the numbers (not Linux).
func (p *ProximaNode) startOpenFilesWatch() {
	maxFiles, maxMappings := maxOpenFiles(), maxMemoryMappings()
	if maxFiles == 0 || maxMappings == 0 {
		return
	}
	p.Log().Infof("[open files] limit: %d, limit of memory mappings: %d", maxFiles, maxMappings)

	var lastWarning time.Time
	p.RepeatInBackground("open_files_watch", openFilesCheckPeriod, func() bool {
		files, err := numOpenFiles(maxFiles)
		if err != nil {
			p.Log().Warnf("[open files] can't count: %v", err)
			return true
		}
		mappings, err := numMemoryMappings()
		if err != nil {
			p.Log().Warnf("[open files] can't count memory mappings: %v", err)
			return true
		}
		warnAgain := time.Since(lastWarning) >= openFilesWarnPeriod
		for _, r := range []struct {
			name, hint string
			n, limit   int
		}{
			{"open files", raiseOpenFilesHint, files, maxFiles},
			{"memory mappings", raiseMappingsHint, mappings, maxMappings},
		} {
			warn, stop := checkOpenFiles(r.n, r.limit)
			if stop {
				p.GracefulShutdown(fmt.Sprintf("%d %s, too close to the limit of %d: %s", r.n, r.name, r.limit, r.hint))
				return false
			}
			if warn && warnAgain {
				lastWarning = time.Now()
				p.Log().Warnf("[open files] %d %s, %d%% of the limit of %d. The node stops when it comes close to the limit: %s",
					r.n, r.name, r.n*100/r.limit, r.limit, r.hint)
			}
		}
		return true
	})
}

// checkOpenFiles warns from 80% of the limit and stops the node at the reserve, which is at most 10%
// of the limit, so that a small limit leaves room to run.
func checkOpenFiles(n, limit int) (warn, stop bool) {
	return n >= limit*4/5, n >= limit-min(openFilesReserve, limit/10)
}

// startDiskSpaceWatch warns when the disk of the databases is nearly full and stops the node before
// they fail to write. Does nothing where the system does not tell the numbers (Windows).
func (p *ProximaNode) startDiskSpaceWatch() {
	var lastWarning time.Time
	p.RepeatInBackground("disk_space_watch", openFilesCheckPeriod, func() bool {
		total, available, _ := diskusage.GetDiskUsage(".") // the databases are in the working directory
		if total == 0 {
			return true
		}
		availableGB := float64(available) / (1 << 30)
		warn, stop := checkDiskSpace(availableGB)
		if stop {
			p.GracefulShutdown(fmt.Sprintf("%.2f GB of disk space left, the node needs at least %d GB: free some space", availableGB, diskSpaceStopGB))
			return false
		}
		if warn && time.Since(lastWarning) >= openFilesWarnPeriod {
			lastWarning = time.Now()
			p.Log().Warnf("[disk space] %.2f GB left. The node stops below %d GB: free some space", availableGB, diskSpaceStopGB)
		}
		return true
	})
}

func checkDiskSpace(availableGB float64) (warn, stop bool) {
	return availableGB < diskSpaceWarnGB, availableGB < diskSpaceStopGB
}

// maxMemoryMappings returns the limit of memory mappings of a process, 0 if unknown.
func maxMemoryMappings() (ret int) {
	if data, err := os.ReadFile("/proc/sys/vm/max_map_count"); err == nil {
		_, _ = fmt.Sscan(string(data), &ret)
	}
	return
}

func numMemoryMappings() (int, error) {
	data, err := os.ReadFile("/proc/self/maps")
	return bytes.Count(data, []byte("\n")), err
}

// maxOpenFiles returns the limit of open files of this process, 0 if unknown.
func maxOpenFiles() int {
	data, err := os.ReadFile("/proc/self/limits")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		var soft int
		if _, err := fmt.Sscanf(line, "Max open files %d", &soft); err == nil {
			return soft
		}
	}
	return 0
}

// numOpenFiles counts the open descriptors of this process. Counting needs a descriptor itself: when
// there is none, the process is at the limit.
func numOpenFiles(limit int) (int, error) {
	dir, err := os.Open("/proc/self/fd")
	if errors.Is(err, syscall.EMFILE) {
		return limit, nil
	}
	if err != nil {
		return 0, err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	return len(names), err
}

// openFilesHint tells what to do about an error caused by the limit of open files, "" for any other
// error. The text is compared because Badger does not wrap the errors it returns.
func openFilesHint(err error) string {
	if !strings.Contains(err.Error(), syscall.EMFILE.Error()) {
		return ""
	}
	return fmt.Sprintf("\nThe limit of open files is reached (%d): %s", maxOpenFiles(), raiseOpenFilesHint)
}
