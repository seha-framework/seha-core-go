package main

import (
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestSuperviseForwardsSIGTERM(t *testing.T) {
	procs := []*exec.Cmd{exec.Command("sleep", "60"), exec.Command("sleep", "60")}
	for _, p := range procs {
		if err := p.Start(); err != nil {
			t.Skip("sleep not available:", err)
		}
	}
	res := make(chan int, 1)
	go func() { res <- supervise(procs) }()
	time.Sleep(200 * time.Millisecond)
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-res:
	case <-time.After(5 * time.Second):
		for _, p := range procs {
			p.Process.Kill()
		}
		t.Fatal("children still running 5 s after SIGTERM")
	}
	for _, p := range procs {
		if p.ProcessState == nil || !p.ProcessState.Exited() && p.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGTERM {
			t.Fatalf("child not stopped by SIGTERM: %v", p.ProcessState)
		}
	}
}

func TestSuperviseStopsOthersWhenOneExits(t *testing.T) {
	procs := []*exec.Cmd{exec.Command("sleep", "60"), exec.Command("true")}
	for _, p := range procs {
		if err := p.Start(); err != nil {
			t.Skip("tools not available:", err)
		}
	}
	res := make(chan int, 1)
	go func() { res <- supervise(procs) }()
	select {
	case <-res:
	case <-time.After(5 * time.Second):
		procs[0].Process.Kill()
		t.Fatal("sleep still running 5 s after its sibling exited")
	}
}
