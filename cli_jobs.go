package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

const (
	maxCLIJobs      = 8
	cliJobTailBytes = 256 << 10
)

type cliJobTail struct {
	mu   sync.Mutex
	data []byte
	end  int64
}

func (tail *cliJobTail) Write(input []byte) (int, error) {
	tail.mu.Lock()
	defer tail.mu.Unlock()
	n := len(input)
	tail.end += int64(n)
	if n >= cliJobTailBytes {
		tail.data = append(tail.data[:0], input[n-cliJobTailBytes:]...)
		return n, nil
	}
	if drop := len(tail.data) + n - cliJobTailBytes; drop > 0 {
		copy(tail.data, tail.data[drop:])
		tail.data = tail.data[:len(tail.data)-drop]
	}
	tail.data = append(tail.data, input...)
	return n, nil
}

func (tail *cliJobTail) read(offset int64) ([]byte, int64, bool, error) {
	tail.mu.Lock()
	defer tail.mu.Unlock()
	if offset > tail.end {
		return nil, 0, false, errors.New("output cursor is ahead of the available bytes")
	}
	start := tail.end - int64(len(tail.data))
	data := tail.data[max(offset, start)-start:]
	return append([]byte(nil), data...), tail.end, offset < start, nil
}

type cliJob struct {
	cancel         context.CancelFunc
	stdout, stderr cliJobTail

	mu         sync.Mutex
	done       bool
	exitCode   int
	timedOut   bool
	canceled   bool
	err        error
	files      map[string][]byte
	fileErrors []string
}

type cliJobs struct {
	ctx    context.Context
	mu     sync.Mutex
	active map[string]*cliJob
	order  []string
	closed bool
	wg     sync.WaitGroup
}

func newCLIJobs(ctx context.Context) *cliJobs {
	return &cliJobs{ctx: ctx, active: make(map[string]*cliJob)}
}

func (jobs *cliJobs) start(bin string, args cliArgs, work cliWorkDir, timeout time.Duration) M {
	jobs.mu.Lock()
	defer jobs.mu.Unlock()
	if jobs.closed || jobs.ctx.Err() != nil || !jobs.makeRoom() {
		work.close()
		return toolResult("no background CLI slot is available", true)
	}
	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		work.close()
		return toolResult("could not create a background command ID", true)
	}
	id := hex.EncodeToString(idBytes)
	var ctx context.Context
	var cancel context.CancelFunc
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(jobs.ctx, timeout)
	} else {
		ctx, cancel = context.WithCancel(jobs.ctx)
	}
	job := &cliJob{cancel: cancel}
	cmd := cliProcess(ctx, bin, args.Argv, args.Stdin, work.dir)
	cmd.Stdout, cmd.Stderr = &job.stdout, &job.stderr
	if err := cmd.Start(); err != nil {
		cancel()
		work.close()
		return toolResult("could not start Lark CLI: "+err.Error(), true)
	}
	jobs.active[id] = job
	jobs.order = append(jobs.order, id)
	jobs.wg.Add(1)
	go func() {
		defer jobs.wg.Done()
		defer cancel()
		defer work.close()
		err := cmd.Wait()
		files, fileErrors := work.collect(args.ReadFiles)
		job.mu.Lock()
		defer job.mu.Unlock()
		job.err = err
		job.exitCode = cmd.ProcessState.ExitCode()
		job.timedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
		job.canceled = errors.Is(ctx.Err(), context.Canceled)
		job.files, job.fileErrors, job.done = files, fileErrors, true
	}()
	return structuredToolResult(M{"job_id": id, "state": "running", "stdout_cursor": 0, "stderr_cursor": 0}, false)
}

// makeRoom retains completed output until a new job needs its slot.
func (jobs *cliJobs) makeRoom() bool {
	if len(jobs.active) < maxCLIJobs {
		return true
	}
	for i, id := range jobs.order {
		job := jobs.active[id]
		job.mu.Lock()
		done := job.done
		job.mu.Unlock()
		if done {
			delete(jobs.active, id)
			jobs.order = append(jobs.order[:i], jobs.order[i+1:]...)
			return true
		}
	}
	return false
}

func (jobs *cliJobs) lookup(id string) *cliJob {
	jobs.mu.Lock()
	defer jobs.mu.Unlock()
	return jobs.active[id]
}

func (jobs *cliJobs) close() {
	jobs.mu.Lock()
	jobs.closed = true
	for _, job := range jobs.active {
		job.cancel()
	}
	jobs.mu.Unlock()
	jobs.wg.Wait()
}

func (a *adapter) callCLIJobTool(tool string, raw json.RawMessage) M {
	var args struct {
		JobID        string `json:"job_id"`
		StdoutCursor int64  `json:"stdout_cursor"`
		StderrCursor int64  `json:"stderr_cursor"`
	}
	if decodeArgs(raw, &args) != nil || len(args.JobID) != 32 || args.StdoutCursor < 0 || args.StderrCursor < 0 {
		return toolResult("expected a job ID and valid output cursors", true)
	}
	if a.jobs == nil {
		return toolResult("background commands are unavailable", true)
	}
	job := a.jobs.lookup(args.JobID)
	if job == nil {
		return toolResult("unknown or expired background job", true)
	}
	if tool == cliJobCancelTool {
		job.mu.Lock()
		defer job.mu.Unlock()
		if job.done {
			return structuredToolResult(M{"job_id": args.JobID, "state": "finished"}, false)
		}
		job.cancel()
		return structuredToolResult(M{"job_id": args.JobID, "state": "cancel_requested"}, false)
	}
	return job.poll(args.JobID, args.StdoutCursor, args.StderrCursor)
}

func (job *cliJob) poll(id string, stdoutCursor, stderrCursor int64) M {
	job.mu.Lock()
	defer job.mu.Unlock()
	stdout, nextOut, droppedOut, err := job.stdout.read(stdoutCursor)
	if err != nil {
		return toolResult(err.Error(), true)
	}
	stderr, nextErr, droppedErr, err := job.stderr.read(stderrCursor)
	if err != nil {
		return toolResult(err.Error(), true)
	}
	result := M{"job_id": id, "state": "running", "stdout_cursor": nextOut, "stderr_cursor": nextErr,
		"stdout_truncated": droppedOut, "stderr_truncated": droppedErr}
	addCLIStream(result, "stdout", stdout)
	addCLIStream(result, "stderr", stderr)
	if job.done {
		result["state"] = "finished"
		result["exit_code"] = job.exitCode
		result["timed_out"] = job.timedOut
		result["canceled"] = job.canceled
		if job.err != nil && job.exitCode < 0 {
			result["process_error"] = job.err.Error()
		}
		if len(job.files) > 0 {
			result["files"] = job.files
		}
		if len(job.fileErrors) > 0 {
			result["file_errors"] = job.fileErrors
		}
	}
	return structuredToolResult(result, job.done && (job.err != nil || len(job.fileErrors) > 0))
}
