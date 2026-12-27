package cliexec

import (
	"context"
	"encoding/json"
	"image"
	_ "image/png"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	codexImageGenFileWait    = 5 * time.Second
	codexImageGenQuietPeriod = 250 * time.Millisecond
)

type pendingCodexImage struct {
	callID   string
	itemID   string
	path     string
	deadline time.Time
}

type codexImageGenerationEvent struct {
	status  string
	callID  string
	path    string
	message string
}

type codexRolloutRecord struct {
	Payload codexRolloutPayload `json:"payload"`
}

type codexRolloutPayload struct {
	Type   string           `json:"type"`
	ID     string           `json:"id"`
	CallID string           `json:"call_id"`
	Name   string           `json:"name"`
	Input  json.RawMessage  `json:"input"`
	Item   codexRolloutItem `json:"item"`
}

type codexRolloutItem struct {
	Type   string `json:"type"`
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Status string `json:"status"`
}

type generatedCodexImage struct {
	id   string
	path string
	mod  time.Time
}

// codexImageGenRollout only retains the fields needed to correlate image
// generation. In particular, tool output, prompts, and other rollout data
// are never copied into events or diagnostics.
type codexImageGenRollout struct {
	*codexRolloutReader
	startedAt time.Time
	onEvent   func(codexImageGenerationEvent)

	pendingCalls []string
	pendingFiles []pendingCodexImage
	published    map[string]bool
}

func newCodexImageGenWatcher(ctx context.Context, codexHome, threadID string, startedAt time.Time, onEvent func(codexImageGenerationEvent)) *codexRolloutWatcher {
	return startCodexRolloutWatcher(ctx, codexHome, threadID, newCodexImageGenRollout(codexHome, threadID, startedAt, onEvent), nil)
}

func newCodexImageGenRollout(codexHome, threadID string, startedAt time.Time, onEvent func(codexImageGenerationEvent)) *codexImageGenRollout {
	if startedAt.IsZero() {
		startedAt = time.Now()
	}
	rollout := &codexImageGenRollout{
		startedAt: startedAt,
		onEvent:   onEvent, published: make(map[string]bool),
	}
	rollout.codexRolloutReader = newCodexRolloutReader(codexHome, threadID, rollout.processLine)
	return rollout
}

// reset forgets the previous thread's generations.
func (r *codexImageGenRollout) reset() {
	r.pendingCalls = nil
	r.pendingFiles = nil
	r.published = make(map[string]bool)
}

func (r *codexImageGenRollout) poll(now time.Time) {
	if r.threadID == "" {
		return
	}
	r.read(now)
	r.resolvePendingImages(now)
}

func (r *codexImageGenRollout) processLine(line []byte, now time.Time) {
	var header struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(line, &header) != nil {
		return
	}
	if header.Type != "response_item" && header.Type != "event_msg" {
		return
	}
	var row codexRolloutRecord
	if json.Unmarshal(line, &row) != nil {
		return
	}
	if header.Type == "response_item" {
		r.processResponseItem(row.Payload)
		return
	}
	r.processEventMessage(row.Payload, now)
}

func (r *codexImageGenRollout) processResponseItem(payload codexRolloutPayload) {
	name := strings.ToLower(payload.Name)
	toolNameMatch := strings.Contains(name, "image_gen") || strings.Contains(name, "imagegen")
	var input string
	inputMatch := payload.Type == "custom_tool_call" && json.Unmarshal(payload.Input, &input) == nil && strings.Contains(input, "image_gen__imagegen(")
	if !inputMatch && !((payload.Type == "function_call" || payload.Type == "custom_tool_call") && toolNameMatch) {
		return
	}
	callID := payload.CallID
	if callID == "" {
		callID = payload.ID
	}
	if callID == "" {
		return
	}
	r.pendingCalls = append(r.pendingCalls, callID)
	r.emit(codexImageGenerationEvent{status: "in_progress", callID: callID})
}

func (r *codexImageGenRollout) processEventMessage(payload codexRolloutPayload, now time.Time) {
	item := payload.Item
	if payload.Type != "item_completed" || item.Type != "Extension" || item.Kind != "image_gen.generation" || !safeCodexPathComponent(item.ID) || r.published[item.ID] {
		return
	}
	callID := r.popCallID(item.ID)
	if item.Status != "completed" {
		r.published[item.ID] = true
		r.emitFailed(callID)
		return
	}
	path := filepath.Join(r.home, "generated_images", r.threadID, item.ID+".png")
	if codexPNGReady(path) {
		r.published[item.ID] = true
		r.emitCompleted(callID, path)
		return
	}
	r.pendingFiles = append(r.pendingFiles, pendingCodexImage{
		callID: callID, itemID: item.ID, path: path, deadline: now.Add(codexImageGenFileWait),
	})
}

func (r *codexImageGenRollout) popCallID(fallback string) string {
	if len(r.pendingCalls) == 0 {
		return fallback
	}
	callID := r.pendingCalls[0]
	r.pendingCalls = r.pendingCalls[1:]
	return callID
}

func (r *codexImageGenRollout) resolvePendingImages(now time.Time) {
	remaining := r.pendingFiles[:0]
	for _, pending := range r.pendingFiles {
		if codexPNGReady(pending.path) {
			r.published[pending.itemID] = true
			r.emitCompleted(pending.callID, pending.path)
			continue
		}
		if !now.Before(pending.deadline) {
			r.published[pending.itemID] = true
			r.emitFailed(pending.callID)
			continue
		}
		remaining = append(remaining, pending)
	}
	r.pendingFiles = remaining
}

func (r *codexImageGenRollout) finishReady(now, finishAt time.Time) bool {
	deadline := finishAt.Add(codexImageGenFileWait)
	if r.threadID == "" {
		return true
	}
	if !r.fileSeen && now.Before(deadline) {
		return false
	}
	if len(r.pendingFiles) > 0 && now.Before(deadline) {
		return false
	}
	if len(r.pendingLine) > 0 && now.Before(deadline) {
		return false
	}
	if !r.lastFileChange.IsZero() && now.Sub(r.lastFileChange) < codexImageGenQuietPeriod && now.Before(deadline) {
		return false
	}
	return true
}

func (r *codexImageGenRollout) finalize(now time.Time) {
	r.poll(now)
	r.resolvePendingImages(now.Add(codexImageGenFileWait))
	r.backupScan()
	r.pendingLine = nil
	r.discardLine = false
	for len(r.pendingCalls) > 0 {
		callID := r.pendingCalls[0]
		r.pendingCalls = r.pendingCalls[1:]
		r.emitFailed(callID)
	}
}

func (r *codexImageGenRollout) backupScan() {
	for _, image := range r.backupImages() {
		callID := r.popCallID(image.id)
		r.published[image.id] = true
		r.emitCompleted(callID, image.path)
	}
}

func (r *codexImageGenRollout) backupImages() []generatedCodexImage {
	if r.threadID == "" || r.home == "" {
		return nil
	}
	directory := filepath.Join(r.home, "generated_images", r.threadID)
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil
	}
	var images []generatedCodexImage
	for _, entry := range entries {
		if entry.IsDir() || strings.ToLower(filepath.Ext(entry.Name())) != ".png" {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
		if !safeCodexPathComponent(id) || r.published[id] {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || info.ModTime().Before(r.startedAt) || !codexPNGReady(filepath.Join(directory, entry.Name())) {
			continue
		}
		images = append(images, generatedCodexImage{id: id, path: filepath.Join(directory, entry.Name()), mod: info.ModTime()})
	}
	sort.Slice(images, func(i, j int) bool {
		if images[i].mod.Equal(images[j].mod) {
			return images[i].id < images[j].id
		}
		return images[i].mod.Before(images[j].mod)
	})
	return images
}

func codexPNGReady(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	_, format, err := image.DecodeConfig(file)
	return err == nil && format == "png"
}

func (r *codexImageGenRollout) emit(event codexImageGenerationEvent) {
	if r.onEvent != nil {
		r.onEvent(event)
	}
}

func (r *codexImageGenRollout) emitCompleted(callID, path string) {
	r.emit(codexImageGenerationEvent{status: "completed", callID: callID, path: path})
}

func (r *codexImageGenRollout) emitFailed(callID string) {
	r.emit(codexImageGenerationEvent{status: "failed", callID: callID, message: "Görsel oluşturulamadı."})
}
