package ai

import (
	"fmt"
	"strings"

	"github.com/hexops/gotextdiff"
	"github.com/hexops/gotextdiff/myers"
	"github.com/hexops/gotextdiff/span"
)

// UnifiedDiff 基于 gotextdiff (Myers 算法) 生成 Unified Diff，用于 sftp_write / sftp_edit 审批预览。
// 当 before 为空时视作新建文件（--- /dev/null）。最多输出 400 行差异，超出部分附带截断摘要。
func UnifiedDiff(filePath, before, after string, _ int) string {
	if before == after {
		return ""
	}
	fromName := "a/" + filePath
	if before == "" {
		fromName = "/dev/null"
	}
	toName := "b/" + filePath

	edits := myers.ComputeEdits(span.URIFromPath(filePath), before, after)
	raw := fmt.Sprint(gotextdiff.ToUnified(fromName, toName, before, edits))
	if raw == "" {
		return ""
	}

	const maxLines = 400
	lines := strings.Split(strings.TrimRight(raw, "\n"), "\n")
	if len(lines) <= maxLines {
		return strings.Join(lines, "\n")
	}
	kept := strings.Join(lines[:maxLines], "\n")
	return fmt.Sprintf("%s\n... (差异共 %d 行，已省略其余 %d 行)", kept, len(lines), len(lines)-maxLines)
}
