package tools

import (
	"fmt"
	"os/exec"
	"sync"
	"testing"
	"time"
)

// Live (see liveBrowser): each chat has a browser of its own (H9.1e); one that
// dies takes nobody else's page with it.
func TestBrowserLiveChatsApart(t *testing.T) {
	s, home := liveBrowser(t, none, 0)
	site, _ := testSite(t)
	var all sync.WaitGroup
	began := time.Now()
	for i := range 3 {
		all.Go(func() {
			r := useBrowser(t, NewBrowser(s, fmt.Sprint("s", i)), `{"action":"open","url":"`+site.URL+`/iki"}`)
			if r.IsError {
				t.Error(r.Output)
			}
		})
	}
	all.Wait()
	t.Log("three at once:", time.Since(began))
	// The browser processes proper: those without a --type.
	mains := func() string {
		out, _ := exec.Command("/bin/sh", "-c", "ps -axo pid,rss,command | grep '"+home+"' | grep -v -e --type= -e grep -e sandbox-exec | awk '{print $1}'").Output()
		return string(out)
	}
	var pids []int
	for rest := mains(); ; {
		var pid int
		if n, _ := fmt.Sscan(rest, &pid); n != 1 {
			break
		}
		pids = append(pids, pid)
		rest = rest[len(fmt.Sprint(pid))+1:]
	}
	if len(pids) != 3 {
		t.Fatal("browsers:", pids)
	}
	out, _ := exec.Command("/bin/sh", "-c", "ps -axo rss,command | grep '"+home+"' | grep -v grep | awk '{n+=$1} END {print n/1024}'").Output()
	t.Logf("three browsers: %s MB", out)
	out, _ = exec.Command("/bin/sh", "-c", "top -l 1 -stats pid,mem,command | grep chrome-head").Output()
	t.Logf("%s", out)
	_ = exec.Command("/bin/kill", "-9", fmt.Sprint(pids[0])).Run()
	time.Sleep(time.Second)
	alive := 0
	for i := range 3 {
		if r := useBrowser(t, NewBrowser(s, fmt.Sprint("s", i)), `{"action":"read"}`); !r.IsError {
			alive++
		}
	}
	if alive != 2 {
		t.Fatal("pages left:", alive)
	}
}
