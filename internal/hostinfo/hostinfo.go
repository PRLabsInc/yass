package hostinfo

import (
	"bufio"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/PRLabsInc/yass/internal/protocol"
)

// Detect inspects the current host and determines available virtualization/container runtimes.
func Detect(dataDir string) protocol.HostCapabilities {
	hostname, _ := os.Hostname()
	totalMB, availMB := readMemInfoMB()
	diskFreeGB := freeDiskGB(dataDir)
	hasKVM := fileExists("/dev/kvm")
	hasZFS := commandExists("zfs")
	hasDocker := commandExists("docker")
	hasContainerd := commandExists("ctr") || commandExists("containerd")

	preferred := "container"
	if hasKVM {
		preferred = "kvm"
	}

	provider, providerName := detectProvider(readDMI)

	return protocol.HostCapabilities{
		Provider:          provider,
		ProviderName:      providerName,
		Hostname:          hostname,
		OS:                runtime.GOOS,
		Arch:              runtime.GOARCH,
		CPUs:              runtime.NumCPU(),
		MemoryTotalMB:     totalMB,
		MemoryAvailableMB: availMB,
		DiskFreeGB:        diskFreeGB,
		HasKVM:            hasKVM,
		HasZFS:            hasZFS,
		HasDocker:         hasDocker,
		HasContainerd:     hasContainerd,
		PreferredRuntime:  preferred,
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func commandExists(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func freeDiskGB(path string) uint64 {
	if path == "" {
		path = "/"
	}
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0
	}
	freeBytes := stat.Bavail * uint64(stat.Bsize)
	return freeBytes / (1024 * 1024 * 1024)
}

func readMemInfoMB() (totalMB, availMB uint64) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "MemTotal:"):
			totalMB = parseKBField(line) / 1024
		case strings.HasPrefix(line, "MemAvailable:"):
			availMB = parseKBField(line) / 1024
		}
	}
	return totalMB, availMB
}

func parseKBField(line string) uint64 {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return 0
	}
	v, _ := strconv.ParseUint(fields[1], 10, 64)
	return v
}
