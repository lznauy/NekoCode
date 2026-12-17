package connect

import (
	"testing"

	controlruntime "nekocode/runtime"
)

func questionView(id string, multiple bool) controlruntime.QuestionView {
	return controlruntime.QuestionView{
		ID: id,
		Questions: []controlruntime.QuestionItem{{
			Question: "pick",
			Options: []controlruntime.QuestionOption{
				{Label: "Alpha"},
				{Label: "Beta"},
			},
			Multiple: multiple,
		}},
	}
}

func TestQuestionTrackerAddRemoveLast(t *testing.T) {
	tr := NewQuestionTracker()
	tr.Add(questionView("q_1", false))
	tr.Add(questionView("q_2", false))
	if tr.LastID() != "q_2" {
		t.Fatalf("LastID = %q, want q_2", tr.LastID())
	}
	tr.Remove("q_2")
	if tr.LastID() != "q_1" {
		t.Fatalf("after removing last, LastID = %q", tr.LastID())
	}
	if _, ok := tr.View("q_1"); !ok {
		t.Fatal("q_1 should still be pending")
	}
	if _, id, err := tr.BuildReply("", "Beta"); err != nil || id != "q_1" {
		t.Fatalf("default answer = %q, %v", id, err)
	}
	tr.Remove("q_1")
	if tr.LastID() != "" {
		t.Fatalf("empty tracker still has %q", tr.LastID())
	}
}

func TestQuestionTrackerBuildReplyByNumberAndLabel(t *testing.T) {
	tr := NewQuestionTracker()
	tr.Add(questionView("q_1", false))

	reply, id, err := tr.BuildReply("", "2") // empty id → latest
	if err != nil || id != "q_1" {
		t.Fatalf("BuildReply: id=%q err=%v", id, err)
	}
	if len(reply.Answers) != 1 || reply.Answers[0][0] != "Beta" {
		t.Fatalf("reply = %+v", reply)
	}

	reply, _, err = tr.BuildReply("q_1", "alp") // label prefix
	if err != nil || reply.Answers[0][0] != "Alpha" {
		t.Fatalf("reply = %+v, err=%v", reply, err)
	}
}

func TestQuestionTrackerMultiSelect(t *testing.T) {
	tr := NewQuestionTracker()
	tr.Add(questionView("q_1", true))

	reply, _, err := tr.BuildReply("q_1", "Alpha, Beta")
	if err != nil || len(reply.Answers[0]) != 2 {
		t.Fatalf("reply = %+v, err=%v", reply, err)
	}

	reply, _, err = tr.BuildMultiOptionReply("q_1", []int{0, 1})
	if err != nil || len(reply.Answers[0]) != 2 {
		t.Fatalf("multi option reply = %+v, err=%v", reply, err)
	}
	if _, _, err := tr.BuildMultiOptionReply("q_1", nil); err == nil {
		t.Fatal("empty multi-select must error")
	}
}

func TestQuestionTrackerOwnsPendingOptions(t *testing.T) {
	for _, source := range []string{"input", "view"} {
		t.Run(source, func(t *testing.T) {
			tr := NewQuestionTracker()
			v := questionView("q_1", false)
			tr.Add(v)
			if source == "view" {
				v, _ = tr.View("q_1")
			}
			v.Questions[0].Options[0].Label = "Changed"
			reply, _, err := tr.BuildOptionReply("q_1", 0)
			if err != nil || reply.Answers[0][0] != "Alpha" {
				t.Fatalf("external edit changed pending reply: %+v, %v", reply, err)
			}
		})
	}
}

func TestQuestionTrackerRejectsPartialMultiOptionReply(t *testing.T) {
	tr := NewQuestionTracker()
	tr.Add(questionView("q_1", true))
	for _, indices := range [][]int{{0, 2}, {-1, 1}} {
		if reply, _, err := tr.BuildMultiOptionReply("q_1", indices); err == nil {
			t.Errorf("selection %v silently became %+v", indices, reply)
		}
	}
}

func TestQuestionTrackerUnknownQuestion(t *testing.T) {
	tr := NewQuestionTracker()
	if _, _, err := tr.BuildReply("", "hi"); err == nil {
		t.Fatal("answer with no pending question must error")
	}
	if _, err := tr.Reject("q_nope"); err == nil {
		t.Fatal("reject of unknown question must error")
	}
}

func TestParseAnswerCommand(t *testing.T) {
	for _, want := range []string{"q_12", "q_223456789012345678901234567890123456789"} {
		id, answer := ParseAnswerCommand("/answer " + want + " hello world")
		if id != want || answer != "hello world" {
			t.Fatalf("id=%q answer=%q", id, answer)
		}
	}
	id, answer := ParseAnswerCommand("/answer just text")
	if id != "" || answer != "just text" {
		t.Fatalf("id=%q answer=%q", id, answer)
	}
	if _, answer = ParseAnswerCommand("/answer"); answer != "" {
		t.Fatalf("bare /answer: answer=%q", answer)
	}
}

func TestMatchQuestionOptionExactAndAmbiguous(t *testing.T) {
	options := []controlruntime.QuestionOption{{Label: "Delete all"}, {Label: "Delete"}, {Label: "Keep"}}
	for _, tc := range []struct {
		token, want string
		ok          bool
	}{
		{"delete", "Delete", true}, {"del", "", false}, {"kee", "Keep", true}, {"1", "Delete all", true},
	} {
		got, ok := matchQuestionOption(options, tc.token)
		if got != tc.want || ok != tc.ok {
			t.Errorf("match(%q) = (%q, %v), want (%q, %v)", tc.token, got, ok, tc.want, tc.ok)
		}
	}
}

func TestMultiPartTextReplyRequiresExactAnswerCount(t *testing.T) {
	view := questionView("q_1", false)
	view.Questions = append(view.Questions, view.Questions[0])
	if reply, err := buildQuestionReply(view, "Alpha | Beta | Alpha"); err == nil {
		t.Fatalf("extra answer silently discarded: %+v", reply)
	}
}

func TestAnswerCommandKeepsTextStartingWithQuestionPrefix(t *testing.T) {
	for _, answer := range []string{"q_table", "q_data is the table", "q_1x"} {
		if id, got := ParseAnswerCommand("/answer " + answer); id != "" || got != answer {
			t.Errorf("answer %q became id %q with text %q", answer, id, got)
		}
	}
}

func TestAnswerCommandDistinguishesCaseSensitiveLabels(t *testing.T) {
	tr := NewQuestionTracker()
	view := questionView("q_1", false)
	view.Questions[0].Options = []controlruntime.QuestionOption{{Label: "US"}, {Label: "us"}}
	tr.Add(view)
	reply, _, err := tr.BuildReply("", "us")
	if err != nil || reply.Answers[0][0] != "us" {
		t.Fatalf("exact label selected the wrong option: %+v, %v", reply, err)
	}
	if _, _, err := tr.BuildReply("", "Us"); err == nil {
		t.Fatal("case-insensitive input selected an ambiguous option")
	}
}

func TestMultiSelectMatchesCaseInsensitiveCommaLabel(t *testing.T) {
	tr := NewQuestionTracker()
	view := questionView("q_1", true)
	view.Questions[0].Options = []controlruntime.QuestionOption{{Label: "Kent, UK"}, {Label: "Berlin"}}
	tr.Add(view)
	reply, _, err := tr.BuildReply("q_1", "kent, uk, berlin")
	if err != nil || len(reply.Answers) != 1 || len(reply.Answers[0]) != 2 || reply.Answers[0][0] != "Kent, UK" || reply.Answers[0][1] != "Berlin" {
		t.Fatalf("case-insensitive multi-select: %+v, %v", reply, err)
	}
}

func TestMultiSelectTextReplyPreservesCommaInOptionLabel(t *testing.T) {
	tr := NewQuestionTracker()
	view := questionView("q_1", true)
	view.Questions[0].Options = []controlruntime.QuestionOption{{Label: "Paris, France"}, {Label: "Berlin"}}
	tr.Add(view)
	for _, custom := range []bool{true, false} {
		view.Questions[0].Custom = custom
		tr.Add(view)
		reply, _, err := tr.BuildReply("q_1", "Paris, France")
		if err != nil || len(reply.Answers) != 1 || len(reply.Answers[0]) != 1 || reply.Answers[0][0] != "Paris, France" {
			t.Fatalf("custom=%v: reply=%+v, err=%v", custom, reply, err)
		}
		reply, _, err = tr.BuildReply("q_1", "Paris, France, Berlin")
		if err != nil || len(reply.Answers[0]) != 2 || reply.Answers[0][0] != "Paris, France" || reply.Answers[0][1] != "Berlin" {
			t.Fatalf("comma-separated choices: %+v, %v", reply, err)
		}
	}
}
