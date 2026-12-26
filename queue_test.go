package main

import (
	"sync"
	"testing"
)

func TestRetryOnlyClaimsFailuresWithInput(t *testing.T) {
	for _, tc := range []struct {
		status  string
		failure string
		missing bool
		accept  bool
	}{
		{"失败", "", false, true},
		{"下载完成（收藏夹处理失败）", "action failed", false, true},
		{"失败", "failed", true, false},
		{"排队中", "", false, false},
		{"排队重试中", "", false, false},
		{"正在无损合并音视频", "", false, false},
		{"完成", "", false, false},
		{"未知状态", "", false, false},
	} {
		// A post-action failure carries an error but does not set CanRetry.
		job := &task{Status: tc.status, Error: tc.failure, CanRetry: tc.status == "失败" && !tc.missing}
		if !tc.missing {
			job.input = &downloadInput{}
		}
		before := *job
		tasks.Lock()
		got := claimRetryLocked(job)
		tasks.Unlock()
		if got != tc.accept {
			t.Fatalf("claim %q = %t, want %t", tc.status, got, tc.accept)
		}
		if !got && *job != before {
			t.Errorf("rejected claim changed %q", tc.status)
		}
		if got && (job.Status != "排队重试中" || job.Error != "" || job.CanRetry) {
			t.Errorf("claim did not clear the failure for %q", tc.status)
		}
	}
}

func TestOnlyOneRetryPerFailure(t *testing.T) {
	job := &task{input: &downloadInput{}}
	for attempt := 0; attempt < 2; attempt++ {
		job.Status = "失败"
		job.Error = "fixture"
		job.CanRetry = true
		var wg sync.WaitGroup
		accepted := 0
		for i := 0; i < 32; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				tasks.Lock()
				defer tasks.Unlock()
				if claimRetryLocked(job) {
					accepted++
				}
			}()
		}
		wg.Wait()
		if accepted != 1 {
			t.Fatalf("failure %d was claimed %d times", attempt, accepted)
		}
	}
}
