package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"amadeus/internal/chatjournal"
)

const responseLimit = 64 << 20

// errJournalOff means the gateway has no journal routes: it runs without
// -chat-journal, or it predates the journal. That is not a difference.
var errJournalOff = errors.New("gateway'de defter uçları yok (gateway -chat-journal ile başlatılmamış ya da eski sürüm)")

// fetch performs one authenticated GET. Errors name the class of failure only:
// the address and the token never reach a message, because this tool's output
// may end up on a screen recording.
func fetch(ctx context.Context, client *http.Client, base, token, path, what string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+path, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("%s adresi geçersiz", what)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		return nil, 0, fmt.Errorf("%s erişilemedi", what)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, responseLimit))
	if err != nil {
		return nil, res.StatusCode, fmt.Errorf("%s yanıtı okunamadı", what)
	}
	return data, res.StatusCode, nil
}

func statusError(what string, status int) error {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("%s yetkisiz (%d); anahtarı kontrol et", what, status)
	}
	return fmt.Errorf("%s beklenmeyen durum döndü (%d)", what, status)
}

func listBackendSessions(ctx context.Context, client *http.Client, base, token string) ([]int64, error) {
	data, status, err := fetch(ctx, client, base, token, "/chat/sessions", "backend")
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, statusError("backend", status)
	}
	var rows []struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(data, &rows); err != nil {
		return nil, errors.New("backend oturum listesi çözülemedi")
	}
	ids := make([]int64, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	return ids, nil
}

func backendMessages(ctx context.Context, client *http.Client, base, token string, id int64) ([]backendItem, error) {
	data, status, err := fetch(ctx, client, base, token, "/chat/sessions/"+strconv.FormatInt(id, 10)+"/messages", "backend")
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, statusError("backend", status)
	}
	var items []backendItem
	if err := json.Unmarshal(data, &items); err != nil {
		return nil, errors.New("backend mesajları çözülemedi")
	}
	return items, nil
}

// journalRows reads a conversation's whole journal page by page. reset is the
// reason when the journal could not honour the cursor (no partial replay).
func journalRows(ctx context.Context, client *http.Client, base, token, conversation string, page int) (rows []chatjournal.Row, reset string, err error) {
	var epoch, after int64
	for {
		q := url.Values{"limit": {strconv.Itoa(page)}}
		if epoch != 0 {
			q.Set("epoch", strconv.FormatInt(epoch, 10))
			q.Set("after_seq", strconv.FormatInt(after, 10))
		}
		data, status, err := fetch(ctx, client, base, token, "/v1/chat/conversations/"+url.PathEscape(conversation)+"/items?"+q.Encode(), "gateway")
		if err != nil {
			return nil, "", err
		}
		if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
			return nil, "", errJournalOff
		}
		if status != http.StatusOK {
			return nil, "", statusError("gateway", status)
		}
		var body struct {
			OK    bool `json:"ok"`
			Epoch int64
			Rows  []chatjournal.Row
			Next  struct {
				Epoch int64 `json:"epoch"`
				Seq   int64 `json:"seq"`
			}
			HasMore bool `json:"has_more"`
			Reset   *chatjournal.Reset
		}
		if err := json.Unmarshal(data, &body); err != nil {
			return nil, "", errors.New("gateway defter yanıtı çözülemedi")
		}
		if !body.OK {
			if body.Reset != nil {
				return nil, body.Reset.Reason, nil
			}
			return nil, "unknown", nil
		}
		rows = append(rows, body.Rows...)
		if !body.HasMore {
			return rows, "", nil
		}
		if body.Next.Seq <= after && body.Next.Epoch == epoch {
			return nil, "", errors.New("gateway defter imleci ilerlemedi")
		}
		epoch, after = body.Next.Epoch, body.Next.Seq
	}
}
