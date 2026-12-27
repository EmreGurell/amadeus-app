package tools

import (
	"context"
	"testing"
)

type nopAppBackend struct{}

func (nopAppBackend) ListChats(context.Context) ([]AppChat, error)       { return nil, nil }
func (nopAppBackend) ListProjects(context.Context) ([]AppProject, error) { return nil, nil }
func (nopAppBackend) MoveChatToProject(context.Context, int, *int) (AppChat, error) {
	return AppChat{}, nil
}

// The parallel-safe set is deliberate (H2.6): every name below was checked
// for state of its own. A tool added to the package lands in neither list
// and fails here until someone decides which one it belongs to.
func TestParallelSafeSetIsExplicit(t *testing.T) {
	wd, err := NewWorkdir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry()
	for _, tool := range []Tool{
		NewReadFile(wd), NewReadMediaFile(wd), NewGlob(wd), NewGrep(wd), NewWebFetch(), NewRecall(nil),
		NewVaultSearch(nil), NewVaultRead(nil), NewProjectSourcesSearch(nil, 1), NewProjectSourcesRead(nil, 1),
		NewGraphQuery("", nil), NewRoomStatus(nil, nil, nil, ""), NewWaitAgent(nil, nil, "", ""), NewListAgents(nil, nil, "", ""),
		NewEditFile(wd), NewWriteFile(wd), NewBash(wd), NewTodoWrite(), NewMemory(nil),
		NewMonitor(JobScope{}), NewTaskStop(JobScope{}),
		NewInviteAgent(nil, nil, nil, "", "", "", 0, 0, nil), NewPostToRoom(nil, nil, "", "", ""),
		NewLeaveRoom(nil, "", ""), NewCloseRoom(nil, "", ""), NewReturnResult(nil, "", "{}"),
		NewInterruptAgent(nil, nil, nil, "", ""), NewCloseAgent(nil, nil, nil, "", ""), NewResumeAgent(nil, nil, nil, nil, "", "", ""),
		NewNotesWrite(nil, nil, ""), NewReportFindings(), NewNotifyUser(nil), NewSendFileToUser(wd, nil), NewArtifact(wd, nil), NewExplore(ExploreConfig{}), NewLSP(wd, nil), NewBrowser(nil, ""), NewComputer(ComputerHost{}), NewComputerAct(ComputerHost{}),
	} {
		reg.Register(tool)
	}
	RegisterAppControl(reg, AppControlConfig{Backend: nopAppBackend{}, AllowWrite: true})

	parallel := map[string]bool{
		ToolRead: true, ToolReadMediaFile: true, ToolGlob: true, ToolGrep: true, ToolWebFetch: true, ToolRecall: true,
		ToolMemorySearch: true, ToolMemoryRead: true, ToolProjectSourcesSearch: true, ToolProjectSourcesRead: true,
		ToolCodeGraph: true, ToolRoomStatus: true, ToolWaitAgent: true, ToolListAgents: true,
		ToolAppSessionCurrent: true, ToolAppChatsList: true, ToolAppProjectsList: true,
		// H6.3a: every call has its own worker.
		ToolExplore: true,
	}
	sequential := map[string]bool{
		ToolEdit: true, ToolWrite: true, ToolBash: true, ToolTodoWrite: true, ToolMemory: true,
		ToolMonitor: true, ToolTaskStop: true,
		ToolInviteAgent: true, ToolSendMessage: true, ToolLeaveRoom: true, ToolCloseRoom: true,
		// H6.1b+c: they change what runs, one call after the other.
		ToolInterruptAgent: true, ToolCloseAgent: true, ToolResumeAgent: true,
		// H6.1a: one result per invite, written in the order it was returned.
		ToolReturnResult:         true,
		ToolAppChatMoveToProject: true,
		// H7.3a: notices keep the order the model wrote them in, and the turn
		// cap and the gap between them count calls one by one.
		ToolNotifyUser: true,
		// H8.6: the lists keep their order.
		ToolReportFindings: true,
		// H4.4c: writes, in the order the model wrote them.
		ToolMemoryWrite: true,
		// H7.3c-1: the same for files, and two cards would be open at once.
		ToolSendFileToUser: true,
		// H7.3d-1: versions are numbered in the order the model wrote them.
		ToolArtifact: true,
		// H8.4a: at most two server processes, one open document at a time on each.
		ToolLSP: true,
		// H9.1a: a chat has one page.
		ToolBrowser: true, ToolBrowserAct: true,
		// H9.1g: one computer, and each step follows the window the last one left.
		ToolComputer: true, ToolComputerAct: true,
	}
	for _, name := range reg.Names() {
		switch {
		case parallel[name]:
			if !reg.ParallelSafe(name) {
				t.Errorf("%s paralel-güvenli işaretli olmalı", name)
			}
		case sequential[name]:
			if reg.ParallelSafe(name) {
				t.Errorf("%s sırayla çalışmalı", name)
			}
		default:
			t.Errorf("%s iki listede de yok: paralel-güvenli mi, karar ver", name)
		}
	}
	if reg.ParallelSafe("Nope") {
		t.Error("bilinmeyen araç paralel-güvenli sayıldı")
	}
	// The legacy spelling resolves to the same tool.
	if !reg.ParallelSafe("read_file") {
		t.Error("eski ad read_file paralel-güvenli sayılmadı")
	}
}
