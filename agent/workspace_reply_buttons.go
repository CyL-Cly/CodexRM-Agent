package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/CyL-Cly/CodexRM-Agent/internal/appserver"
)

const replyButtonsStart = "<!-- codexrm:reply-buttons:start -->"
const replyButtonsEnd = "<!-- codexrm:reply-buttons:end -->"
const replyButtonsBody = `## CodexRM 回复按钮（可选）

本段仅用于会话工作目录正好是本文件所在目录时；从上级目录继承时忽略本段。
如果最终回复有适合用户选择的下一步，可以在回复末尾附一个顶层 codexrm-actions 代码围栏。
围栏内容是 JSON 二维数组，最多三行、每行最多两个按钮，例如 [[{"label":"列出改动","prompt":"请列出改动。"}]]。
每个按钮包含 label 和 prompt（仅填入草稿，不自动发送），或用 url 代替 prompt（仅 HTTPS，由用户确认后打开）。
不要在按钮中放敏感数据，也不要用按钮代替审批。没有合适的选项时不要输出围栏。`

func (a *Agent) prepareWorkspaceReplyButtons(ctx context.Context, app *appserver.Client, method string, params map[string]any) error {
	var cwd string
	switch method {
	case "thread/start":
		cwd, _ = params["cwd"].(string)
		if cwd == "" {
			cwd = a.cfg.Cwd
		}
	case "thread/resume", "thread/fork":
		id, _ := params["threadId"].(string)
		if id == "" {
			return nil
		}
		raw, err := app.Call(ctx, "thread/read", map[string]any{"threadId": id, "includeTurns": false})
		if err != nil {
			return err
		}
		var result struct{ Thread struct{ Cwd string } }
		if err := json.Unmarshal(raw, &result); err != nil {
			return err
		}
		cwd = result.Thread.Cwd
	default:
		return nil
	}
	if cwd == "" {
		return nil
	}
	// Serialize with workspace list edits and explicit toggles. Only a saved workspace may be changed.
	a.mu.Lock()
	defer a.mu.Unlock()
	raw, err := os.ReadFile(filepath.Join(a.cfg.DataDir, "workspaces.json"))
	if errors.Is(err, os.ErrNotExist) {
		if samePath(a.cfg.Cwd, cwd) {
			return syncReplyButtonInstructions(a.cfg.Cwd, true)
		}
		return nil
	}
	if err != nil {
		return err
	}
	var workspaces []workspace
	if err := json.Unmarshal(raw, &workspaces); err != nil {
		return err
	}
	for _, w := range workspaces {
		if samePath(w.Path, cwd) {
			return syncReplyButtonInstructions(w.Path, !w.ReplyButtonsDisabled)
		}
	}
	return nil
}

func syncReplyButtonInstructions(dir string, enabled bool) error {
	if !filepath.IsAbs(dir) {
		return errors.New("工作区必须是绝对路径")
	}
	// Codex prefers an existing nonempty override. Never create an override, which would hide user rules.
	paths := []string{filepath.Join(dir, "AGENTS.override.md"), filepath.Join(dir, "AGENTS.md")}
	for i, path := range paths {
		old, info, err := readReplyInstructions(path)
		if err != nil {
			return err
		}
		if enabled && i == 0 && len(bytes.TrimSpace(old)) == 0 {
			continue
		}
		next, err := workspaceReplyInstructions(old, enabled)
		if err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
		if !bytes.Equal(old, next) {
			if err := replaceReplyInstructions(path, old, next, info); err != nil {
				return err
			}
		}
		if enabled {
			break
		}
	}
	return nil
}

func workspaceReplyInstructions(old []byte, enabled bool) ([]byte, error) {
	text := string(old)
	start, end := strings.Index(text, replyButtonsStart), strings.Index(text, replyButtonsEnd)
	if start >= 0 || end >= 0 {
		if start < 0 || end <= start || strings.Count(text, replyButtonsStart) != 1 || strings.Count(text, replyButtonsEnd) != 1 {
			return nil, errors.New("回复按钮的管理标记不完整，未修改已有规则")
		}
		if enabled {
			return old, nil
		}
		end += len(replyButtonsEnd)
		block := replyButtonsStart + "\n" + replyButtonsBody + "\n" + replyButtonsEnd
		if strings.ReplaceAll(text[start:end], "\r\n", "\n") != block {
			return nil, errors.New("回复按钮的受管段落已被手动修改，未覆盖")
		}
		if strings.HasSuffix(text[:start], "\r\n\r\n") {
			start -= 4
		} else if strings.HasSuffix(text[:start], "\n\n") {
			start -= 2
		}
		if strings.HasPrefix(text[end:], "\r\n") {
			end += 2
		} else if strings.HasPrefix(text[end:], "\n") {
			end++
		}
		return []byte(text[:start] + text[end:]), nil
	}
	if !enabled || strings.Contains(text, "codexrm-actions") {
		return old, nil
	}
	block := "\n\n" + replyButtonsStart + "\n" + replyButtonsBody + "\n" + replyButtonsEnd + "\n"
	if strings.Contains(text, "\r\n") {
		block = strings.ReplaceAll(block, "\n", "\r\n")
	}
	return []byte(text + block), nil
}

func readReplyInstructions(path string) ([]byte, os.FileInfo, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s 不是普通文件，未修改", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, nil, fmt.Errorf("%s 在读取期间已变化", path)
	}
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && len(data) > limit {
		err = fmt.Errorf("%s 过大，未修改", path)
	}
	return data, opened, err
}

func replaceReplyInstructions(path string, old, next []byte, info os.FileInfo) error {
	if info == nil {
		// O_EXCL also works on filesystems that do not support hard links (such as Android shared storage).
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		if err != nil {
			return err
		}
		_, err = f.Write(next)
		closeErr := f.Close()
		if err != nil {
			return err
		}
		return closeErr
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".codexrm-agents-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = f.Chmod(info.Mode().Perm())
	if err == nil {
		_, err = f.Write(next)
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	current, now, err := readReplyInstructions(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(current, old) || now == nil || !os.SameFile(info, now) {
		return fmt.Errorf("%s 在写入前已变化，请重试", path)
	}
	return os.Rename(f.Name(), path)
}
