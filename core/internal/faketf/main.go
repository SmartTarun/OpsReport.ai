// Command faketf imitates the parts of the terraform CLI the apply wrapper uses,
// with a file-based backend lock, so recovery tests can SIGKILL a real process
// tree mid-apply without needing cloud credentials.
//
//	FAKETF_APPLY_SECONDS  how long apply runs (float)
//	FAKETF_FAIL=1         apply fails (and, like terraform, unlocks)
//	FAKETF_IGNORE_TERM=1  ignore SIGTERM/SIGINT (a hung provider)
package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

const lockFile = ".faketf.lock"

type lockInfo struct{ ID, Who, Operation string }

func main() {
	if len(os.Args) < 2 {
		os.Exit(2)
	}
	switch os.Args[1] {
	case "apply":
		apply()
	case "plan":
		l := acquire("OperationTypePlan")
		release(l)
	case "force-unlock":
		forceUnlock(os.Args[len(os.Args)-1])
	default:
		fmt.Fprintln(os.Stderr, "faketf: unsupported", os.Args[1])
		os.Exit(2)
	}
}

func acquire(op string) lockInfo {
	b := make([]byte, 16)
	rand.Read(b)
	h, _ := os.Hostname()
	l := lockInfo{ID: hex.EncodeToString(b), Who: fmt.Sprintf("faketf@%s/%d", h, os.Getpid()), Operation: op}
	f, err := os.OpenFile(lockFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		var cur lockInfo
		raw, _ := os.ReadFile(lockFile)
		json.Unmarshal(raw, &cur)
		fmt.Fprintf(os.Stderr, "\nError: Error acquiring the state lock\n\nLock Info:\n  ID:        %s\n  Path:      %s\n  Operation: %s\n  Who:       %s\n  Version:   0.0.0-fake\n\n",
			cur.ID, lockFile, cur.Operation, cur.Who)
		os.Exit(1)
	}
	json.NewEncoder(f).Encode(l)
	f.Sync()
	f.Close()
	return l
}

func release(l lockInfo) {
	var cur lockInfo
	raw, err := os.ReadFile(lockFile)
	if err == nil && json.Unmarshal(raw, &cur) == nil && cur.ID == l.ID {
		os.Remove(lockFile)
	}
}

func forceUnlock(id string) {
	var cur lockInfo
	raw, err := os.ReadFile(lockFile)
	if err != nil || json.Unmarshal(raw, &cur) != nil || cur.ID != id {
		fmt.Fprintln(os.Stderr, "Failed to unlock state: lock ID mismatch")
		os.Exit(1)
	}
	os.Remove(lockFile)
	fmt.Println("Terraform state has been successfully unlocked!")
}

func apply() {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	l := acquire("OperationTypeApply")
	os.WriteFile(".faketf.apply.pid", []byte(strconv.Itoa(os.Getpid())), 0o600)
	secs, _ := strconv.ParseFloat(os.Getenv("FAKETF_APPLY_SECONDS"), 64)
	deadline := time.After(time.Duration(secs * float64(time.Second)))
	for {
		select {
		case <-sigs:
			if os.Getenv("FAKETF_IGNORE_TERM") == "1" {
				continue
			}
			fmt.Fprintln(os.Stderr, "Interrupt received. Gracefully shutting down...")
			release(l)
			os.Exit(1)
		case <-deadline:
			if os.Getenv("FAKETF_FAIL") == "1" {
				fmt.Fprintln(os.Stderr, "Error: creating resource: AccessDenied")
				release(l)
				os.Exit(1)
			}
			f, _ := os.OpenFile("applies.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			fmt.Fprintf(f, "%s applied by pid %d\n", os.Args[len(os.Args)-1], os.Getpid())
			f.Close()
			release(l)
			fmt.Println("Apply complete! Resources: 1 added, 0 changed, 0 destroyed.")
			os.Exit(0)
		}
	}
}
