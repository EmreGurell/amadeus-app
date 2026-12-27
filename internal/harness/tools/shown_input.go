package tools

import (
	"encoding/json"
	"strings"
)

// shownInputTools are the tools with a ShownInput (ShownInputTool) by name,
// for what shows a call without a registry at hand: the gate's card (H7.3d-1
// fix round 1), a bridge CLI's own events, the list of what waits. A tool that
// gets a ShownInput goes here too (TestShownInputToolsAreAllByName, engine).
var shownInputTools = map[string]Tool{
	ToolNotifyUser:     NewNotifyUser(nil),
	ToolSendFileToUser: NewSendFileToUser(nil, nil),
	ToolArtifact:       NewArtifact(nil, nil),
	ToolReportFindings: NewReportFindings(),
	ToolMemoryWrite:    NewNotesWrite(nil, nil, ""),
	ToolBrowserAct:     NewBrowserAct(BrowserActHost{}),
	ToolComputerAct:    NewComputerAct(ComputerHost{}),
	ToolCronCreate:     NewCronCreate(nil),
	ToolScheduleWakeup: NewScheduleWakeup(nil),
}

// ShownCallInput is what is shown of the arguments of a call of the tool
// named name: its ShownInput, or input itself for a tool without one.
func ShownCallInput(name string, input json.RawMessage) json.RawMessage {
	if t, ok := shownInputTools[CanonicalToolName(name)]; ok {
		return ShownInput(t, input)
	}
	return input
}

// ShownCallSummary is one line for a card about such a call, made from what is
// shown of its arguments (ShownCallInput); "" for every other tool. These
// tools ask nothing of their own accord, so only a rule of the person's opens
// such a card, which would otherwise say nothing of the call.
func ShownCallSummary(name string, shown json.RawMessage) string {
	var in struct {
		Title   string   `json:"title"`
		Message string   `json:"message"`
		Path    string   `json:"path"`
		Bytes   int64    `json:"bytes"`
		Paths   []string `json:"paths"`
		Caption string   `json:"caption"`
	}
	_ = json.Unmarshal(shown, &in)
	line := ""
	switch CanonicalToolName(name) {
	case ToolArtifact:
		line = "Artifact: " + in.Title
		if in.Path != "" {
			line += " (" + in.Path + ")"
		} else {
			line += " (" + FileSizeText(in.Bytes) + ")"
		}
	case ToolNotifyUser:
		line = "Bildirim: "
		if in.Title != "" {
			line += in.Title + " - "
		}
		line += in.Message
	case ToolSendFileToUser:
		line = "Dosya: " + strings.Join(in.Paths, ", ")
		if in.Caption != "" {
			line += " - " + in.Caption
		}
	}
	return noticeLine(line)
}
