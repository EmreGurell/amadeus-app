package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"amadeus/internal/accounts"
	"amadeus/internal/agyacp"
	"amadeus/internal/router"
)

type chatAttachmentInput struct {
	prompt            string
	args              []string
	ollamaFiles       []router.StreamAttachment
	streamAttachments []router.StreamAttachment
	readOnlyRoots     []string
}

const (
	maxEmbeddedTextFileBytes  int64 = 256 << 10
	maxEmbeddedTextTotalBytes int64 = 1 << 20
)

func (t *chatTurn) attachmentInput(ctx context.Context, account accounts.Account) (chatAttachmentInput, error) {
	out := chatAttachmentInput{prompt: t.body.Prompt}
	if len(t.attachments) == 0 {
		return out, nil
	}
	switch strings.ToLower(account.Brand) {
	case "codex":
		if t.session != nil {
			return t.codexBridgeAttachmentInput(out)
		}
		// The read-only Codex sandbox can read paths outside workDir, so keep
		// attachment paths instead of copying files.
		return t.codexAttachmentInput(out), nil
	case "claude":
		return t.claudeAttachmentInput(out)
	case agyacp.Brand:
		return t.antigravityAttachmentInput(out)
	case "ollama":
		return t.ollamaAttachmentInput(ctx, account, out)
	default:
		return out, attachmentInputError{message: "bu hedef ek kabul etmiyor: " + account.Brand}
	}
}

func (t *chatTurn) codexAttachmentInput(out chatAttachmentInput) chatAttachmentInput {
	var pathAttachments []Attachment
	for _, attachment := range t.attachments {
		if attachment.Kind == attachmentImage {
			out.args = append(out.args, "-i", attachment.Path)
		} else {
			pathAttachments = append(pathAttachments, attachment)
		}
	}
	out.prompt = appendAttachmentPaths(out.prompt, pathAttachments)
	return out
}

func (t *chatTurn) codexBridgeAttachmentInput(out chatAttachmentInput) (chatAttachmentInput, error) {
	textFiles := textAttachments(t.attachments)
	var err error
	out.prompt, out.readOnlyRoots, err = appendBridgeTextAttachments(out.prompt, textFiles)
	if err != nil {
		return out, err
	}
	for _, attachment := range t.attachments {
		switch attachment.Kind {
		case attachmentImage:
			out.args = append(out.args, "-i", attachment.Path)
		case attachmentPDF:
			return out, attachmentInputError{message: codexBridgePDFUnsupportedReason}
		}
	}
	return out, nil
}

// The MCP Read tool shows images to Codex since H2.9a (measured with codex-cli
// 0.160.1: the image block reaches the model) and reads PDFs since H2.9a-3
// (through poppler, when installed). A PDF attachment is still refused here:
// Codex has no PDF input, and this flow does not yet hand the attachment to
// Read as a file (its path in the prompt plus a read-only root, as
// appendBridgeTextAttachments does for text).
const codexBridgePDFUnsupportedReason = "Codex approval bridge does not accept PDF attachments yet: Codex has no PDF input, and the attachment is not handed to the MCP Read tool (which can read PDFs) as a file"

// antigravityAttachmentInput is Claude's without a PDF, which this bridge does
// not send, and without a path the CLI would have to read by itself (it reads
// files through the bridge only).
func (t *chatTurn) antigravityAttachmentInput(out chatAttachmentInput) (chatAttachmentInput, error) {
	for _, attachment := range t.attachments {
		if attachment.Kind == attachmentPDF {
			return out, attachmentInputError{message: antigravityPDFUnsupportedReason}
		}
	}
	if t.session == nil && len(textAttachments(t.attachments)) > 0 {
		return out, attachmentInputError{message: "Antigravity ile metin dosyası yalnız sohbette eklenebilir"}
	}
	return t.claudeAttachmentInput(out)
}

const antigravityPDFUnsupportedReason = "Antigravity sohbetinde PDF eklenemiyor"

func (t *chatTurn) claudeAttachmentInput(out chatAttachmentInput) (chatAttachmentInput, error) {
	textFiles := textAttachments(t.attachments)
	if t.session != nil {
		var err error
		out.prompt, out.readOnlyRoots, err = appendBridgeTextAttachments(out.prompt, t.attachments)
		if err != nil {
			return out, err
		}
	} else {
		out.prompt = appendAttachmentPaths(out.prompt, textFiles)
		for _, attachment := range textFiles {
			out.args = append(out.args, "--add-dir", filepath.Dir(attachment.Path))
		}
	}
	for _, attachment := range t.attachments {
		if attachment.Kind == attachmentText {
			out.streamAttachments = append(out.streamAttachments, router.StreamAttachment{
				Name: attachment.Name, Kind: string(attachment.Kind), Path: attachment.Path, MIME: attachment.MIME,
			})
			continue
		}
		out.streamAttachments = append(out.streamAttachments, router.StreamAttachment{
			Name: attachment.Name, Kind: string(attachment.Kind), Path: attachment.Path, MIME: attachment.MIME,
		})
	}
	return out, nil
}

func textAttachments(attachments []Attachment) []Attachment {
	var out []Attachment
	for _, attachment := range attachments {
		if attachment.Kind == attachmentText {
			out = append(out, attachment)
		}
	}
	return out
}

func appendBridgeTextAttachments(prompt string, attachments []Attachment) (string, []string, error) {
	var sections []string
	var readOnlyRoots []string
	var embeddedBytes int64
	for index, attachment := range attachments {
		if attachment.Kind != attachmentText {
			continue
		}
		name := router.SanitizeAttachmentName(attachment.Name)
		// Checked for a file too large to embed as well: its path is handed to
		// the CLI to read.
		stored, err := statStoredAttachment(attachment.Path)
		if errors.Is(err, errStoredAttachmentNotRegular) {
			return "", nil, fmt.Errorf("text attachment %s is not a regular file", attachment.Name)
		}
		if err != nil {
			return "", nil, fmt.Errorf("stat text attachment %s: %w", attachment.Name, err)
		}
		// A text too large to embed is read by the CLI from its path: its
		// directory becomes a read-only root, as the real directory stat saw.
		readByPath := func() error {
			root, err := stored.readOnlyRoot()
			if err != nil {
				return fmt.Errorf("text attachment %s is not a regular file", attachment.Name)
			}
			readOnlyRoots = appendReadOnlyRoot(readOnlyRoots, root)
			sections = append(sections, fmt.Sprintf("Ek %d: %s isteme gömülemedi; Read ile oku: %s.", index+1, name, attachment.Path))
			return nil
		}
		remaining := maxEmbeddedTextTotalBytes - embeddedBytes
		if stored.info.Size() > maxEmbeddedTextFileBytes || stored.info.Size() > remaining {
			if err := readByPath(); err != nil {
				return "", nil, err
			}
			continue
		}
		file, err := stored.open()
		if err != nil {
			return "", nil, fmt.Errorf("read text attachment %s: %w", attachment.Name, err)
		}
		content, fits, err := readTextAttachmentWithinLimit(file, min(remaining, maxEmbeddedTextFileBytes))
		if err != nil {
			return "", nil, fmt.Errorf("read text attachment %s: %w", attachment.Name, err)
		}
		if !fits {
			if err := readByPath(); err != nil {
				return "", nil, err
			}
			continue
		}
		embeddedBytes += int64(len(content))
		sections = append(sections, embeddedTextSection(index, name, content))
	}
	return withEmbeddedTextSections(prompt, sections), readOnlyRoots, nil
}

// embeddedTextSection is one text attachment inside the prompt: its place
// among the message's attachments (index, from 0), its sanitized name, its
// content. The bridge and the native main chat embed text the same way.
func embeddedTextSection(index int, name, content string) string {
	return fmt.Sprintf("Ek %d: %s\n%s", index+1, name, content)
}

// withEmbeddedTextSections is prompt followed by its embedded text
// attachments, or prompt alone when there are none.
func withEmbeddedTextSections(prompt string, sections []string) string {
	if len(sections) == 0 {
		return prompt
	}
	return prompt + "\n\nEkli metin dosyaları:\n\n" + strings.Join(sections, "\n\n---\n\n")
}

// readTextAttachmentWithinLimit reads at most limit bytes of file and closes
// it; false means the file holds more.
func readTextAttachmentWithinLimit(file *os.File, limit int64) (string, bool, error) {
	content, readErr := io.ReadAll(io.LimitReader(file, limit+1))
	closeErr := file.Close()
	if readErr != nil {
		return "", false, readErr
	}
	if closeErr != nil {
		return "", false, closeErr
	}
	if int64(len(content)) > limit {
		return "", false, nil
	}
	return string(content), true, nil
}

func appendReadOnlyRoot(roots []string, root string) []string {
	for _, existing := range roots {
		if existing == root {
			return roots
		}
	}
	return append(roots, root)
}

func (t *chatTurn) ollamaAttachmentInput(ctx context.Context, account accounts.Account, out chatAttachmentInput) (chatAttachmentInput, error) {
	textSections, images, err := t.collectOllamaAttachments()
	if err != nil {
		return out, err
	}
	if len(images) > 0 {
		vision, err := ollamaModelHasVisionWithClient(ctx, account.BaseURL, account.Model, t.deps.ollamaHTTPClient)
		if err != nil {
			return out, attachmentUpstreamError{err: err}
		}
		if !vision {
			return out, attachmentInputError{message: fmt.Sprintf("Bu model görselleri okuyamıyor (%s)", account.Model)}
		}
		out.ollamaFiles = images
	}
	if len(textSections) > 0 {
		out.prompt += "\n\nEkli metin dosyaları (dosya içeriği):\n\n" + strings.Join(textSections, "\n\n---\n\n")
	}
	return out, nil
}

// ollamaPDFUnsupportedMessage refuses a PDF attachment on an Ollama turn.
const ollamaPDFUnsupportedMessage = "Ollama sohbetinde PDF eki işlenmiyor: bu akış Ollama'ya yalnız görselleri ve metin dosyalarının içeriğini gönderir; PDF'i kaldır"

func (t *chatTurn) collectOllamaAttachments() ([]string, []router.StreamAttachment, error) {
	var totalTextBytes int64
	var textSections []string
	var images []router.StreamAttachment
	for _, attachment := range t.attachments {
		switch attachment.Kind {
		case attachmentPDF:
			// The model is not the limit: this flow sends Ollama only the
			// images and the text of text files, and has no way to pass a PDF.
			return nil, nil, attachmentInputError{message: ollamaPDFUnsupportedMessage}
		case attachmentImage:
			images = append(images, router.StreamAttachment{Name: attachment.Name, Kind: string(attachment.Kind), Path: attachment.Path})
		case attachmentText:
			remaining := int64(maxOllamaTextBytes) - totalTextBytes
			content, err := readTextAttachment(attachment, remaining)
			if err != nil {
				var inputErr attachmentInputError
				if errors.As(err, &inputErr) {
					return nil, nil, inputErr
				}
				return nil, nil, fmt.Errorf("read attachment %s: %w", attachment.Name, err)
			}
			totalTextBytes += int64(len(content))
			textSections = append(textSections, fmt.Sprintf("Ek: %s\n%s", strconv.Quote(attachment.Name), content))
		}
	}
	return textSections, images, nil
}

func (t *chatTurn) markAttachmentsSent() error {
	if len(t.body.Attachments) == 0 || t.deps.attachments == nil {
		return nil
	}
	if err := t.deps.attachments.MarkAttached(t.body.Attachments); err != nil {
		return fmt.Errorf("mark sent attachments: %w", err)
	}
	return nil
}

func appendAttachmentPaths(prompt string, attachments []Attachment) string {
	if len(attachments) == 0 {
		return prompt
	}
	var section strings.Builder
	section.WriteString("\n\nEkli dosyalar (mutlak yollar):\n")
	for _, attachment := range attachments {
		section.WriteString("- ")
		section.WriteString(attachment.Path)
		section.WriteByte('\n')
	}
	return prompt + strings.TrimRight(section.String(), "\n")
}

func readTextAttachment(attachment Attachment, limit int64) (string, error) {
	file, err := openStoredAttachment(attachment.Path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	content, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return "", err
	}
	if int64(len(content)) > limit {
		return "", attachmentInputError{message: "Ollama metin ekleri toplam 1 MB sınırını aşıyor"}
	}
	return string(content), nil
}
