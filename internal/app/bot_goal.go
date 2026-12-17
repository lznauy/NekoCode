package app

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"nekocode/agent/mode"
	"nekocode/internal/command"
	"nekocode/internal/i18n"
	"nekocode/internal/slash"
	"nekocode/protocol"
	"nekocode/session"
)

const goalContinuationLimit = 3

func goalSummary(g *session.Goal) string {
	switch g.Status {
	case "review":
		return "Goal awaits your review. Use /goal accept or /goal refine <criterion>."
	case "blocked":
		return "Goal stopped after a continuation produced no tool evidence. Use /goal to inspect progress."
	case "budget_limited":
		return "Goal reached its continuation limit. Use /goal resume to renew the budget."
	default:
		return "Goal [" + g.Status + "] " + g.Objective
	}
}

func goalStatus(g *session.Goal) string {
	if g == nil {
		return "No session goal. Use /goal <objective>."
	}
	s := fmt.Sprintf("Goal [%s] %s\nAutomatic continuations: %d/%d", g.Status, g.Objective, g.Attempts, goalContinuationLimit)
	if g.Status == "review" && g.Proposal != "" {
		s += "\nProposed criterion (use /goal confirm): " + g.Proposal
	}
	if g.Criteria != "" {
		s += "\nUser criterion: " + g.Criteria
	}
	if g.Check != "" {
		s += "\nAcceptance command: " + g.Check
		if g.CheckTest != "" {
			s += "\nRequired Go test: " + g.CheckTest
		}
	} else if g.Delegated {
		s += "\nAcceptance delegated to the agent."
	}
	if g.Evidence != "" {
		s += "\n" + g.Evidence
	}
	if g.Status == "review" {
		s += "\nUse /goal accept, /goal refine <criterion>, /goal check <command>, or /goal delegate."
	}
	return s
}

func (b *Bot) saveGoal(g *session.Goal) error {
	snapshot := b.captureCurrentSession()
	snapshot.Goal = g
	return b.sessions.persist(snapshot)
}

func (s *sessionState) goalMenu(ctx context.Context, argText string) (protocol.CommandMenu, bool) {
	if argText != "" {
		return protocol.CommandMenu{}, false
	}
	g := s.store.CurrentGoal()
	lang := i18n.FromContext(ctx, i18n.Chinese)
	menu := protocol.CommandMenu{Title: lang.Text("会话目标", "Session goal")}
	if g != nil {
		menu.Title += " · " + g.Status
		menu.Items = append(menu.Items, protocol.CommandMenuItem{Label: "查看详情", Description: g.Objective, Value: "/goal", Submit: true})
		for _, op := range goalActions {
			if goalActionIssue(g, op) != "" {
				continue
			}
			menu.Items = append(menu.Items, protocol.CommandMenuItem{Label: op, Value: "/goal " + op, Submit: !goalNeedsInput(op)})
		}
	}
	menu.Items = append(menu.Items, protocol.CommandMenuItem{Label: "设置目标", Value: "/goal set", Description: "输入目标并开始执行"})
	return menu, true
}

var goalActions = []string{"pause", "resume", "accept", "confirm", "refine", "check", "delegate", "clear"}

func goalNeedsInput(op string) bool { return op == "refine" || op == "check" }

// The command and its menu must agree about which actions can change a goal.
func goalActionIssue(g *session.Goal, op string) string {
	switch op {
	case "accept":
		if g.Status != "review" {
			return "Only a goal awaiting review can be accepted."
		}
	case "confirm":
		if g.Status != "review" || g.Proposal == "" {
			return "No proposed criterion awaits confirmation."
		}
	case "pause", "resume":
		if g.Status == "completed" {
			return goalStatus(g)
		}
	}
	return ""
}

// Work on the private copy returned by CurrentGoal. A nonempty reply is
// informational and must never be committed or start a run.
func editGoal(g *session.Goal, arg string) (*session.Goal, string) {
	if arg == "" {
		return nil, goalStatus(g)
	}
	op, detail := slash.CutWord(arg)
	op = strings.ToLower(op)
	if !slices.Contains(goalActions, op) {
		if op == "set" {
			if detail == "" {
				return nil, "Usage: /goal set <objective>"
			}
			arg = detail
		}
		return &session.Goal{Objective: arg, Status: "active"}, ""
	}
	if g == nil && op != "clear" {
		return nil, goalStatus(nil)
	}
	if goalNeedsInput(op) {
		if detail == "" {
			return nil, "Usage: /goal " + op + " <criterion>"
		}
	} else if detail != "" {
		return nil, "Usage: /goal " + op
	}
	if op == "clear" {
		return nil, ""
	}
	if reply := goalActionIssue(g, op); reply != "" {
		return nil, reply
	}
	switch op {
	case "accept":
		g.Status = "completed"
		return g, ""
	case "pause":
		g.Status = "paused"
		return g, ""
	case "confirm":
		detail = g.Proposal
		fallthrough
	case "refine":
		if g.Criteria != "" {
			g.Criteria += "\n"
		}
		g.Criteria += detail
		g.Proposal, g.Check, g.CheckTest, g.Delegated = "", "", "", false
	case "delegate":
		g.Check, g.CheckTest, g.Delegated = "", "", true
	case "check":
		if problem := setGoalCheck(g, detail); problem != "" {
			return nil, problem
		}
	}
	g.Status = "active"
	g.Attempts, g.RecentObservations = 0, nil
	return g, ""
}

func setGoalCheck(g *session.Goal, detail string) string {
	test := ""
	if flag, args := slash.CutWord(detail); flag == "--test" {
		name, pkg := slash.CutWord(args)
		if name == "" || len(strings.Fields(pkg)) > 1 || strings.HasPrefix(pkg, "-") {
			return "Usage: /goal check --test <exact-go-test-name> [package]"
		}
		if pkg == "" {
			pkg = "."
		}
		quoted, err := syntax.Quote(pkg, syntax.LangPOSIX)
		if err != nil {
			return "Invalid Go package argument."
		}
		test, detail = name, "go test -json -count=1 "+quoted
	}
	g.Check, g.CheckTest, g.Delegated = detail, test, false
	return ""
}

func (b *Bot) goalCommand(ctx context.Context, arg string) (protocol.CommandResult, error) {
	if err := ctx.Err(); err != nil {
		return protocol.CommandResult{}, err
	}
	g, reply := editGoal(b.sessions.store.CurrentGoal(), arg)
	if reply != "" {
		return command.Handled(reply)
	}
	start := g != nil && g.Status == "active"
	if start && b.InteractionMode() != mode.Standard {
		return command.Handled("Select /mode standard to work on a goal.")
	}
	if g != nil {
		g.PendingFrom = ""
	}
	if err := b.saveGoal(g); err != nil {
		return protocol.CommandResult{}, err
	}
	if start {
		status := ""
		if !protocol.HasCommandStatusDisplay(ctx) {
			status = goalStatus(g)
		}
		return protocol.CommandResult{Action: protocol.CommandContinue, Output: status, AgentInput: "Work toward the active session goal:\n" + g.Objective}, nil
	}
	return command.Handled(goalStatus(g))
}

// PendingGoalRun binds an automatic continuation to its immediately preceding
// run. Replacing, pausing or clearing the goal revokes the pending admission.
func (b *Bot) PendingGoalRun(previous string) bool {
	g := b.sessions.store.CurrentGoal()
	return g != nil && g.Status == "active" && g.PendingFrom == previous && previous != ""
}

func (b *Bot) ActiveSessionGoal() bool { return b.sessions.goalRunning.Load() }
