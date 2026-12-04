package event

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
)

// maxTranscriptTail is how much of the end of a transcript is scanned.
const maxTranscriptTail = 2 << 20

// TranscriptTitle returns the customTitle of the last
// {"type":"custom-title","customTitle":...,"sessionId":...} record in the
// last 2 MiB of the JSONL transcript at path whose sessionId matches
// sessionID (a missing sessionId matches). It returns "" when none is found.
// The transcript format is not a documented contract, so every failure
// degrades to "".
func TranscriptTitle(path, sessionID string) string {
	if path == "" {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()

	st, err := f.Stat()
	if err != nil {
		return ""
	}
	if st.Size() > maxTranscriptTail {
		if _, err := f.Seek(st.Size()-maxTranscriptTail, io.SeekStart); err != nil {
			return ""
		}
	}

	var title string
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		// Cheap pre-filter before JSON decoding; a partial first line (from
		// the seek) simply fails to decode and is skipped.
		if bytes.Contains(line, []byte(`"custom-title"`)) {
			var rec struct {
				Type        string `json:"type"`
				CustomTitle string `json:"customTitle"`
				SessionID   string `json:"sessionId"`
			}
			if json.Unmarshal(line, &rec) == nil && rec.Type == "custom-title" &&
				rec.CustomTitle != "" && (rec.SessionID == "" || rec.SessionID == sessionID) {
				title = rec.CustomTitle
			}
		}
		if err != nil {
			break
		}
	}
	return title
}
