package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// Proc is one child started in its own process group so Stop can
// reap the whole tree.
type Proc struct {
	Name string
	Cmd  *exec.Cmd
	Log  string
	PGID int
}

// Procs tracks every child of a stack.
type Procs struct {
	mu   sync.Mutex
	list []*Proc
}

func (ps *Procs) add(p *Proc) {
	ps.mu.Lock()
	ps.list = append(ps.list, p)
	ps.mu.Unlock()
}

func (ps *Procs) snapshot() []*Proc {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	out := make([]*Proc, len(ps.list))
	copy(out, ps.list)
	return out
}

// Start launches bin with args, logging to logPath, in a new process group.
func (ps *Procs) Start(name, bin, logPath string, env []string, args ...string) (*Proc, error) {
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return nil, err
	}
	logf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, args...)
	cmd.Stdout = logf
	cmd.Stderr = logf
	cmd.Env = append(os.Environ(), env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		_ = logf.Close()
		return nil, fmt.Errorf("start %s: %w", name, err)
	}
	pgid, err := syscall.Getpgid(cmd.Process.Pid)
	if err != nil {
		pgid = cmd.Process.Pid
	}
	p := &Proc{Name: name, Cmd: cmd, Log: logPath, PGID: pgid}
	ps.add(p)
	go func() {
		_ = cmd.Wait()
		_ = logf.Close()
	}()
	return p, nil
}

// Kill sends SIGKILL to the process group (crash-recovery tests).
func (p *Proc) Kill() error {
	if p == nil || p.Cmd == nil || p.Cmd.Process == nil {
		return nil
	}
	_ = syscall.Kill(-p.PGID, syscall.SIGKILL)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !pidAlive(p.Cmd.Process.Pid) {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("%s (pid %d) still alive after SIGKILL", p.Name, p.Cmd.Process.Pid)
}

// StopAll SIGTERMs every group, then SIGKILLs leftovers.
func (ps *Procs) StopAll() {
	for _, p := range ps.snapshot() {
		if p.Cmd == nil || p.Cmd.Process == nil {
			continue
		}
		_ = syscall.Kill(-p.PGID, syscall.SIGTERM)
	}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		alive := false
		for _, p := range ps.snapshot() {
			if p.Cmd != nil && p.Cmd.Process != nil && pidAlive(p.Cmd.Process.Pid) {
				alive = true
				break
			}
		}
		if !alive {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, p := range ps.snapshot() {
		if p.Cmd != nil && p.Cmd.Process != nil {
			_ = syscall.Kill(-p.PGID, syscall.SIGKILL)
		}
	}
	time.Sleep(200 * time.Millisecond)
}

// AlivePIDs returns PIDs from this tracker that are still running.
func (ps *Procs) AlivePIDs() []int {
	var out []int
	for _, p := range ps.snapshot() {
		if p.Cmd != nil && p.Cmd.Process != nil && pidAlive(p.Cmd.Process.Pid) {
			out = append(out, p.Cmd.Process.Pid)
		}
	}
	return out
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil
}
