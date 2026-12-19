package director

import (
	"bytes"
	"encoding/json"
)

type Deployment struct {
	Name   string   `json:"name"`
	Teams  []string `json:"teams"`
	Locked bool     `json:"locked"`
}

type Instance struct {
	ID        string  `json:"id"`
	AgentID   string  `json:"agent_id"`
	Job       string  `json:"job"`
	Index     FlexStr `json:"index"`
	CID       string  `json:"cid"`
	ExpectsVM bool    `json:"expects_vm"`
}

type ResurrectionConfig struct {
	Content string `json:"content"`
}

// FlexStr accepts a JSON string or number, since the director sends an
// instance's index as an integer.
type FlexStr string

func (f *FlexStr) UnmarshalJSON(b []byte) error {
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		*f = ""
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = FlexStr(s)
		return nil
	}
	*f = FlexStr(string(bytes.TrimSpace(b)))
	return nil
}

func (f FlexStr) String() string { return string(f) }
