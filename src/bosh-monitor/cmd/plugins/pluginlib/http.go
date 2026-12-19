package pluginlib

import (
	"context"
	"fmt"
	"io"
	"net/http"
)

// SendRequest sends req and logs "failure: <reason>" when it fails or gets a
// non-2xx response.
func SendRequest(ctx context.Context, client *http.Client, cmds chan<- *Command, req *http.Request, failure string) {
	resp, err := client.Do(req.WithContext(ctx))
	if err != nil {
		SendCommand(ctx, cmds, LogCommand("error", fmt.Sprintf("%s: %v", failure, err)))
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		SendCommand(ctx, cmds, LogCommand("error", fmt.Sprintf("%s: %s", failure, resp.Status)))
	}
}
