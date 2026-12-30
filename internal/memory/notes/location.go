package notes

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"amadeus/internal/memory/vaultread"
)

// Where the notes are is the person's choice (H4.4b), kept beside the undo
// history, which is closed to the sandboxed shell. It is read when the gateway
// starts: the lists, the agents and the writes then share one folder.

// ErrFolder is a folder that cannot hold the notes; its text is for the person.
type ErrFolder string

func (e ErrFolder) Error() string { return string(e) }

func locationPath(history string) string { return filepath.Join(history, "location.json") }

// LoadLocation is the chosen folder, "" when none was chosen.
func LoadLocation(history string) (string, error) {
	if history == "" {
		return "", nil
	}
	data, err := os.ReadFile(locationPath(history))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	var saved struct {
		Folder string `json:"folder"`
	}
	if err == nil {
		err = json.Unmarshal(data, &saved)
	}
	if err == nil && !filepath.IsAbs(saved.Folder) {
		err = errors.New("not a full path")
	}
	// What was checked is the real path: a link put in its place since is
	// another folder. One that is gone stays the choice.
	if real, realErr := filepath.EvalSymlinks(saved.Folder); err == nil && realErr == nil && vaultread.SameName(real) != vaultread.SameName(saved.Folder) {
		err = errors.New("the chosen folder is another one by now")
	}
	if err != nil {
		return "", fmt.Errorf("notes: location: %w", err)
	}
	return saved.Folder, nil
}

// SaveLocation checks folder and keeps it as the notes' folder, by its real
// path. closed are the gateway's own directories: every note folder is read by
// the agents, so it may not hold them or lie in them.
func SaveLocation(history, folder string, closed []string) (string, error) {
	if history == "" {
		return "", errors.New("notes: no harness directory")
	}
	real, err := checkFolder(folder, closed)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(map[string]string{"folder": real})
	if err != nil {
		return "", err
	}
	return real, writePrivate(locationPath(history), data)
}

func checkFolder(folder string, closed []string) (string, error) {
	if !filepath.IsAbs(folder) {
		return "", ErrFolder("Klasörün tam yolu gerekli")
	}
	real, err := filepath.EvalSymlinks(folder)
	if err != nil {
		return "", ErrFolder("Klasör bulunamadı ya da açılamadı")
	}
	if info, err := os.Stat(real); err != nil || !info.IsDir() {
		return "", ErrFolder("Bu bir klasör değil")
	}
	if _, err := os.ReadDir(real); err != nil {
		return "", ErrFolder("Klasör okunamıyor; erişim izni gerekebilir")
	}
	home, err := os.UserHomeDir()
	if err == nil {
		home, err = filepath.EvalSymlinks(home)
	}
	if err != nil {
		return "", err
	}
	rel, inHome := below(home, real)
	disk, onVolume := below("/Volumes", real)
	onVolume = onVolume && disk != "." || otherDrive(filepath.VolumeName(home), filepath.VolumeName(real), real)
	if (!inHome && !onVolume) || rel == "." {
		return "", ErrFolder("Ev klasörünün içinden ya da bağlı bir diskten bir klasör seç")
	}
	if inHome {
		parts := strings.Split(vaultread.SameName(rel), "/")
		for _, part := range parts {
			if strings.HasPrefix(part, ".") {
				return "", ErrFolder("Gizli bir klasör not klasörü olamaz")
			}
		}
		// iCloud Drive, where Obsidian's own vaults are, is in Library.
		if parts[0] == "appdata" || parts[0] == "library" && (len(parts) < 3 || parts[1] != "mobile documents") {
			return "", ErrFolder("Sistem klasörü not klasörü olamaz")
		}
		if len(parts) == 1 {
			switch parts[0] {
			case "documents", "desktop", "downloads":
				return "", ErrFolder("Bu klasörün tamamı yerine içinde bir klasör seç")
			}
		}
	}
	for _, dir := range closed {
		if dir == "" {
			continue
		}
		dir, err := filepath.Abs(dir)
		if err != nil {
			return "", err
		}
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			dir = r
		}
		_, in := below(dir, real)
		_, around := below(real, dir)
		if in || around {
			return "", ErrFolder("Amadeus'un kendi dosyalarının klasörü not klasörü olamaz")
		}
	}
	return real, nil
}

// below is p relative to dir, and whether it is dir or in it, whatever case
// the names are written in. The answer is written with slashes.
func below(dir, p string) (string, bool) {
	rel, err := filepath.Rel(vaultread.SameName(dir), vaultread.SameName(p))
	if err != nil {
		return "", false
	}
	return inside(rel, filepath.Separator)
}

// inside is rel, written with the separator sep, with slashes, and whether it
// stays in the directory it is relative to. Windows writes "..\other": taken
// for a name, every folder there lay in every other one.
func inside(rel string, sep rune) (string, bool) {
	rel = strings.ReplaceAll(rel, string(sep), "/")
	return rel, rel != ".." && !strings.HasPrefix(rel, "../")
}

// otherDrive says whether real is a folder on another drive than home's
// (D:\Notes): Windows' own /Volumes. Not the drive itself and not a share.
func otherDrive(home, drive, real string) bool {
	return len(drive) == 2 && drive[1] == ':' && !strings.EqualFold(home, drive) && len(strings.Trim(real[2:], `\/`)) > 0
}
