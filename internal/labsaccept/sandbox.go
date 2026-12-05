package labsaccept

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Snapshot is what existed on the runner before the connector's test code ran.
// Sweep removes everything that is not in it.
type Snapshot struct {
	PIDs       []int    `json:"pids"`
	Containers []string `json:"containers"`
}

type procInfo struct {
	pid, ppid int
	stat      string
	comm      string
}

// TakeSnapshot records the running processes and all containers (running or
// not). Docker being absent is recorded as no containers; Docker being present
// but failing to answer is an error, because a sweep could not then be trusted.
func TakeSnapshot(ctx context.Context) (Snapshot, error) {
	procs, err := listProcs(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	var s Snapshot
	for _, p := range procs {
		s.PIDs = append(s.PIDs, p.pid)
	}
	s.Containers, err = listContainers(ctx)
	return s, err
}

// SweepOutcome says what Sweep had to remove.
type SweepOutcome struct {
	KilledPIDs        []int
	RemovedContainers []string
}

// Sweep kills every process and removes every container that was not present in
// the snapshot, then verifies none remain. It exists because the connector's
// test code is untrusted: a setsid child escapes a process-group kill, and a
// `docker run -d` container outlives the test, and either one would otherwise
// still be running when a later step holds the job's runtime token (readable
// from that step's /proc/<pid>/environ by the same user, or by root through
// sudo). It returns an error if anything remains after the final round, and the
// job must then fail: a result produced beside a live stranger is not worth keeping.
//
// The sweep is hygiene, not a security control. It narrows what a stray process
// can read; it does not contain a connector that is trying to get around it
// (it can race the sweep, or act through the runner user's sudo and docker
// access before the sweep starts). The limit on damage is that each connector
// runs in its own workflow run with no secrets in it.
//
// The sweep's own process and its ancestors are never killed. Container
// runtime processes (containerd shims and their children) are left to the
// container removal.
func Sweep(ctx context.Context, snap Snapshot, logf func(string, ...any)) (SweepOutcome, error) {
	var out SweepOutcome
	had := map[int]bool{}
	for _, p := range snap.PIDs {
		had[p] = true
	}
	hadC := map[string]bool{}
	for _, c := range snap.Containers {
		hadC[c] = true
	}
	var lastP []int
	var lastC []string
	for round := 0; round < 6; round++ {
		procs, err := listProcs(ctx)
		if err != nil {
			return out, err
		}
		lastP = selectVictims(procs, had, os.Getpid(), hasLiveThreads)
		for _, pid := range lastP {
			if err := killPID(ctx, pid); err != nil {
				logf("kill -9 %d failed: %v", pid, err)
			}
		}
		cs, err := listContainers(ctx)
		if err != nil {
			return out, err
		}
		lastC = lastC[:0]
		for _, c := range cs {
			if !hadC[c] {
				lastC = append(lastC, c)
			}
		}
		for _, c := range lastC {
			if cmd := exec.CommandContext(ctx, "docker", "rm", "-f", "-v", c); cmd.Run() != nil {
				logf("docker rm -f %s failed", c)
			}
		}
		out.KilledPIDs = append(out.KilledPIDs, lastP...)
		out.RemovedContainers = append(out.RemovedContainers, lastC...)
		if len(lastP) == 0 && len(lastC) == 0 {
			// Nothing found this round: either already clean, or a previous
			// round's kills have landed. One quiet round after any removal is
			// the verification.
			return out, nil
		}
		time.Sleep(300 * time.Millisecond)
	}
	logSurvivors(ctx, lastP, logf)
	return out, fmt.Errorf("sweep did not converge: %d processes and %d containers still appearing (pids %v)", len(lastP), len(lastC), lastP)
}

// selectVictims returns the pids that did not exist before the test, are not
// the sweep or one of its ancestors, are not zombies, are not kernel threads,
// and are not part of the container runtime's own tree.
//
// Kernel threads (pid 2, kthreadd, and its descendants, such as the kworkers a
// Docker teardown spawns) ignore SIGKILL and kill returns 0, so they reappear
// as victims every round and the sweep never converges.
//
// A "Z" process is skipped unless liveThreads reports other threads still
// running: when a main thread exits first, ps shows "Zl" but the process is
// alive, and SIGKILL to its pid kills the whole group. liveThreads may be nil.
func selectVictims(procs []procInfo, had map[int]bool, self int, liveThreads func(pid int) bool) []int {
	byPID := map[int]procInfo{}
	for _, p := range procs {
		byPID[p.pid] = p
	}
	protected := map[int]bool{}
	for pid := self; pid > 1; {
		protected[pid] = true
		p, ok := byPID[pid]
		if !ok {
			break
		}
		pid = p.ppid
	}
	inRuntime := func(pid int) bool {
		for i := 0; i < 64 && pid > 1; i++ {
			p, ok := byPID[pid]
			if !ok {
				return false
			}
			if strings.HasPrefix(p.comm, "containerd-shim") || p.comm == "docker-proxy" {
				return true
			}
			pid = p.ppid
		}
		return false
	}
	var v []int
	for _, p := range procs {
		if had[p.pid] || protected[p.pid] || inRuntime(p.pid) {
			continue
		}
		if strings.HasPrefix(p.stat, "Z") && !(liveThreads != nil && liveThreads(p.pid)) {
			continue
		}
		if p.pid == 2 || isDescendant(byPID, p.pid, 2) {
			continue
		}
		// The ps and docker children of this very sweep are descendants of self.
		if isDescendant(byPID, p.pid, self) {
			continue
		}
		v = append(v, p.pid)
	}
	sort.Ints(v)
	return v
}

func isDescendant(byPID map[int]procInfo, pid, anc int) bool {
	for i := 0; i < 64 && pid > 1; i++ {
		p, ok := byPID[pid]
		if !ok {
			return false
		}
		if p.ppid == anc {
			return true
		}
		pid = p.ppid
	}
	return false
}

// killPID sends SIGKILL. A process that already exited (ESRCH) is not an error.
func killPID(ctx context.Context, pid int) error {
	err := syscall.Kill(pid, syscall.SIGKILL)
	if err == syscall.EPERM {
		// A process the test started as root through sudo.
		return exec.CommandContext(ctx, "sudo", "-n", "kill", "-9", strconv.Itoa(pid)).Run()
	}
	if err == syscall.ESRCH {
		return nil
	}
	return err
}

// hasLiveThreads reports a process with more than one thread in
// /proc/<pid>/status. Anywhere /proc is missing or unreadable it answers false.
func hasLiveThreads(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return false
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "Threads:"); ok {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			return err == nil && n > 1
		}
	}
	return false
}

// logSurvivors says what the processes that outlived every round are, so a
// failed sweep can be diagnosed from the log.
func logSurvivors(ctx context.Context, pids []int, logf func(string, ...any)) {
	procs, err := listProcs(ctx)
	if err != nil {
		logf("survivors: cannot list processes: %v", err)
		return
	}
	byPID := map[int]procInfo{}
	for _, p := range procs {
		byPID[p.pid] = p
	}
	for _, pid := range pids {
		p, ok := byPID[pid]
		if !ok {
			logf("survivor pid=%d is gone now", pid)
			continue
		}
		cmdline, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
		cl := strings.TrimSpace(strings.ReplaceAll(string(cmdline), "\x00", " "))
		if len(cl) > 300 {
			cl = cl[:300]
		}
		logf("survivor pid=%d ppid=%d state=%s comm=%s cmdline=%q", p.pid, p.ppid, p.stat, p.comm, cl)
	}
}

func listProcs(ctx context.Context) ([]procInfo, error) {
	out, err := exec.CommandContext(ctx, "ps", "-eo", "pid=,ppid=,stat=,comm=").Output()
	if err != nil {
		return nil, fmt.Errorf("ps: %w", err)
	}
	return parsePS(out), nil
}

func parsePS(b []byte) []procInfo {
	var ps []procInfo
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 4 {
			continue
		}
		pid, e1 := strconv.Atoi(f[0])
		ppid, e2 := strconv.Atoi(f[1])
		if e1 != nil || e2 != nil {
			continue
		}
		ps = append(ps, procInfo{pid: pid, ppid: ppid, stat: f[2], comm: f[3]})
	}
	return ps
}

func listContainers(ctx context.Context) ([]string, error) {
	if _, err := exec.LookPath("docker"); err != nil {
		return nil, nil
	}
	out, err := exec.CommandContext(ctx, "docker", "ps", "-a", "-q", "--no-trunc").Output()
	if err != nil {
		return nil, fmt.Errorf("docker ps: %w", err)
	}
	var ids []string
	for _, l := range strings.Fields(string(out)) {
		ids = append(ids, l)
	}
	return ids, nil
}

// WriteSnapshot and ReadSnapshot persist a Snapshot between workflow steps.
func WriteSnapshot(path string, s Snapshot) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

func ReadSnapshot(path string) (Snapshot, error) {
	var s Snapshot
	b, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(b, &s)
}
