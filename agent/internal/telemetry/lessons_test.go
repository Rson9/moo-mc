package telemetry

import (
	"strings"
	"testing"
)

func TestSaveAndRecallLessons(t *testing.T) {
	dir := t.TempDir()
	Init(dir)
	defer Close()

	if !SaveLesson("农田经营", "农田需要水边4格内湿润耕地+照明，被踩毁时可用锄头在水边重新开垦并插火把防刷怪", "farm,wheat,hoe", "agent") {
		t.Fatal("expected SaveLesson to succeed")
	}
	if !SaveLesson("漏斗流水线", "放漏斗时用 facing 指向目标箱子或熔炉，可实现自动熔炼与存储", "redstone,hopper,furnace", "planner") {
		t.Fatal("expected second SaveLesson to succeed")
	}
	// Deduplicate exact lesson text
	if !SaveLesson("农田经营", "农田需要水边4格内湿润耕地+照明，被踩毁时可用锄头在水边重新开垦并插火把防刷怪", "farm", "agent") {
		t.Fatal("expected dedup SaveLesson to succeed")
	}

	all := RecallLessons("", 3)
	if len(all) != 2 {
		t.Fatalf("expected 2 deduplicated lessons for empty query, got %d", len(all))
	}
	got := RecallLessons("农田 锄头", 3)
	if len(got) != 1 || got[0].Topic != "农田经营" {
		t.Fatalf("expected only matching 农田经营 lesson for farm query, got %+v", got)
	}
	rendered := FormatLessons(all)
	if !strings.Contains(rendered, "[农田经营]") || !strings.Contains(rendered, "[漏斗流水线]") {
		t.Fatalf("unexpected FormatLessons output: %s", rendered)
	}
}
