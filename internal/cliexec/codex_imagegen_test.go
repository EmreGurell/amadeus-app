package cliexec

import (
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testImageGenStartOne = `{"type":"response_item","payload":{"type":"custom_tool_call","id":"ctc-one","call_id":"call-one","name":"exec","input":"// tools.image_gen__imagegen({prompt:\"fixture\"})"}}`
const testImageGenStartTwo = `{"type":"response_item","payload":{"type":"function_call","id":"item-two","call_id":"call-two","name":"imagegen","input":{"prompt":"fixture"}}}`

func TestCodexImageGenRolloutPairsTwoImagesFIFO(t *testing.T) {
	home := t.TempDir()
	threadID := "thread-fixture"
	generatedDir := filepath.Join(home, "generated_images", threadID)
	if err := os.MkdirAll(generatedDir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"exec-one", "exec-two"} {
		writeCodexTestPNG(t, filepath.Join(generatedDir, id+".png"))
	}
	var events []codexImageGenerationEvent
	r := newCodexImageGenRollout(home, threadID, time.Now().Add(-time.Minute), func(event codexImageGenerationEvent) {
		events = append(events, event)
	})
	r.processLine([]byte(testImageGenStartOne), time.Now())
	r.processLine([]byte(testImageGenStartTwo), time.Now())
	r.processLine([]byte(testImageGenCompleted("exec-one", "completed")), time.Now())
	r.processLine([]byte(testImageGenCompleted("exec-two", "completed")), time.Now())
	if len(events) != 4 {
		t.Fatalf("events = %+v, want two starts and two completions", events)
	}
	if events[0].status != "in_progress" || events[0].callID != "call-one" || events[1].status != "in_progress" || events[1].callID != "call-two" {
		t.Fatalf("start events = %+v", events[:2])
	}
	if events[2].status != "completed" || events[2].callID != "call-one" || !strings.HasSuffix(events[2].path, "exec-one.png") {
		t.Fatalf("first completion = %+v", events[2])
	}
	if events[3].status != "completed" || events[3].callID != "call-two" || !strings.HasSuffix(events[3].path, "exec-two.png") {
		t.Fatalf("second completion = %+v", events[3])
	}
}

func TestCodexImageGenRolloutFailureAndMissedStart(t *testing.T) {
	home := t.TempDir()
	threadID := "thread-fixture"
	generatedDir := filepath.Join(home, "generated_images", threadID)
	if err := os.MkdirAll(generatedDir, 0700); err != nil {
		t.Fatal(err)
	}
	writeCodexTestPNG(t, filepath.Join(generatedDir, "exec-missed.png"))
	var events []codexImageGenerationEvent
	r := newCodexImageGenRollout(home, threadID, time.Now().Add(-time.Minute), func(event codexImageGenerationEvent) {
		events = append(events, event)
	})
	r.processLine([]byte(testImageGenStartOne), time.Now())
	r.processLine([]byte(testImageGenCompleted("exec-failed", "failed")), time.Now())
	r.processLine([]byte(testImageGenCompleted("exec-missed", "completed")), time.Now())
	if len(events) != 3 {
		t.Fatalf("events = %+v", events)
	}
	if events[1].status != "failed" || events[1].callID != "call-one" || events[1].message != "Görsel oluşturulamadı." {
		t.Fatalf("failed generation event = %+v", events[1])
	}
	if events[2].status != "completed" || events[2].callID != "exec-missed" {
		t.Fatalf("completion with missed start = %+v", events[2])
	}
}

func TestCodexImageGenWaitsForCompletedPNGFile(t *testing.T) {
	home := t.TempDir()
	threadID := "thread-fixture"
	var events []codexImageGenerationEvent
	r := newCodexImageGenRollout(home, threadID, time.Now(), func(event codexImageGenerationEvent) {
		events = append(events, event)
	})
	now := time.Now()
	r.processLine([]byte(testImageGenCompleted("exec-delayed", "completed")), now)
	if len(events) != 0 || len(r.pendingFiles) != 1 {
		t.Fatalf("completion was emitted before its PNG appeared")
	}
	path := filepath.Join(home, "generated_images", threadID, "exec-delayed.png")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	writeCodexTestPNG(t, path)
	r.resolvePendingImages(now.Add(100 * time.Millisecond))
	if len(events) != 1 || events[0].status != "completed" || events[0].callID != "exec-delayed" {
		t.Fatalf("delayed PNG completion was not published")
	}
}

func TestCodexImageGenRolloutBuffersPartialLine(t *testing.T) {
	home := t.TempDir()
	threadID := "thread-fixture"
	rolloutPath := testCodexRolloutPath(t, home, threadID)
	var events []codexImageGenerationEvent
	r := newCodexImageGenRollout(home, threadID, time.Now(), func(event codexImageGenerationEvent) {
		events = append(events, event)
	})
	line := testImageGenStartOne
	split := strings.Index(line, `"input"`)
	if split < 0 {
		t.Fatal("fixture has no input field")
	}
	if err := os.WriteFile(rolloutPath, []byte(line[:split]), 0600); err != nil {
		t.Fatal(err)
	}
	r.poll(time.Now())
	if len(events) != 0 {
		t.Fatalf("partial line emitted events: %+v", events)
	}
	file, err := os.OpenFile(rolloutPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(line[split:] + "\n"); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	r.poll(time.Now())
	if len(events) != 1 || events[0].status != "in_progress" || events[0].callID != "call-one" {
		t.Fatalf("completed partial line events = %+v", events)
	}
}

func TestCodexImageGenRolloutSkipsOversizedLineAndContinues(t *testing.T) {
	home := t.TempDir()
	threadID := "thread-fixture"
	rolloutPath := testCodexRolloutPath(t, home, threadID)
	if err := os.WriteFile(rolloutPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	var events []codexImageGenerationEvent
	r := newCodexImageGenRollout(home, threadID, time.Now(), func(event codexImageGenerationEvent) {
		events = append(events, event)
	})

	file, err := os.OpenFile(rolloutPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(strings.Repeat("x", maxCodexRolloutLineBytes+1)); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	r.poll(time.Now())
	if !r.discardLine || len(r.pendingLine) != 0 || len(events) != 0 {
		t.Fatalf("oversized partial line state: discard=%t buffered=%d events=%+v", r.discardLine, len(r.pendingLine), events)
	}

	file, err = os.OpenFile(rolloutPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("\n" + testImageGenStartOne + "\n"); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	r.poll(time.Now())
	if len(events) != 1 || events[0].status != "in_progress" || events[0].callID != "call-one" {
		t.Fatalf("valid line after oversized line events = %+v", events)
	}
}

func TestCodexImageGenRolloutSkipsOldResumeLines(t *testing.T) {
	home := t.TempDir()
	threadID := "thread-fixture"
	rolloutPath := testCodexRolloutPath(t, home, threadID)
	if err := os.WriteFile(rolloutPath, []byte(testImageGenStartOne+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var events []codexImageGenerationEvent
	r := newCodexImageGenRollout(home, threadID, time.Now(), func(event codexImageGenerationEvent) {
		events = append(events, event)
	})
	file, err := os.OpenFile(rolloutPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(testImageGenStartTwo + "\n"); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	r.poll(time.Now())
	if len(events) != 1 || events[0].callID != "call-two" {
		t.Fatalf("resume events = %+v, want only current turn", events)
	}
}

func TestCodexImageGenRolloutIgnoresUnknownAndMalformedLines(t *testing.T) {
	var events []codexImageGenerationEvent
	r := newCodexImageGenRollout(t.TempDir(), "thread-fixture", time.Now(), func(event codexImageGenerationEvent) {
		events = append(events, event)
	})
	r.processLine([]byte(`{"type":"world_state","payload":{"text":"image_gen__imagegen("}}`), time.Now())
	r.processLine([]byte(`{"type":"session_meta","payload":{"text":"imagegen"}}`), time.Now())
	r.processLine([]byte(`{"type":"response_item","payload":`), time.Now())
	if len(events) != 0 {
		t.Fatalf("ignored records emitted events: %+v", events)
	}
}

func TestCodexImageGenBackupScanUsesTurnMtimeAndFailsUnmatchedStart(t *testing.T) {
	home := t.TempDir()
	threadID := "thread-fixture"
	rolloutPath := testCodexRolloutPath(t, home, threadID)
	if err := os.WriteFile(rolloutPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	startedAt := time.Now().Add(-time.Minute).Truncate(time.Second)
	generatedDir := filepath.Join(home, "generated_images", threadID)
	if err := os.MkdirAll(generatedDir, 0700); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(generatedDir, "exec-old.png")
	newPath := filepath.Join(generatedDir, "exec-new.png")
	for _, path := range []string{oldPath, newPath} {
		writeCodexTestPNG(t, path)
	}
	if err := os.Chtimes(oldPath, startedAt.Add(-time.Minute), startedAt.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(newPath, startedAt.Add(time.Second), startedAt.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var events []codexImageGenerationEvent
	r := newCodexImageGenRollout(home, threadID, startedAt, func(event codexImageGenerationEvent) {
		events = append(events, event)
	})
	r.processLine([]byte(testImageGenStartOne), time.Now())
	r.processLine([]byte(testImageGenStartTwo), time.Now())
	r.finalize(time.Now())
	if len(events) != 4 {
		t.Fatalf("backup scan events = %+v", events)
	}
	if events[2].status != "completed" || events[2].callID != "call-one" || !strings.HasSuffix(events[2].path, "exec-new.png") {
		t.Fatalf("backup completion = %+v", events[2])
	}
	if events[3].status != "failed" || events[3].callID != "call-two" {
		t.Fatalf("unmatched started event = %+v", events[3])
	}
}

func TestCodexImageGenWatcherStopsWhenTurnIsCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	watcher := newCodexImageGenWatcher(ctx, t.TempDir(), "", time.Now(), nil)
	cancel()
	select {
	case <-watcher.done:
	case <-time.After(time.Second):
		t.Fatal("image generation watcher did not stop after cancellation")
	}
	watcher.Finish()
}

func testImageGenCompleted(id, status string) string {
	return `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"Extension","kind":"image_gen.generation","id":"` + id + `","status":"` + status + `"}}}`
}

func testCodexRolloutPath(t *testing.T, home, threadID string) string {
	t.Helper()
	directory := filepath.Join(home, "sessions", "2026", "10", "06")
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(directory, "rollout-fixture-"+threadID+".jsonl")
}

func writeCodexTestPNG(t *testing.T, path string) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	imageData := image.NewRGBA(image.Rect(0, 0, 2, 3))
	imageData.Set(0, 0, color.White)
	if err := png.Encode(file, imageData); err != nil {
		t.Fatal(err)
	}
}
