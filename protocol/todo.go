package protocol

import "nekocode/protocol/todo"

type TodoItem = todo.Item

const (
	MaxTodoItems        = todo.MaxItems
	TodoCreateTool      = "todo_create"
	TodoUpdateTool      = "todo_update"
	LegacyTodoWriteTool = "todo_write"
)

func IsTodoTool(name string) bool { return name == TodoCreateTool || name == TodoUpdateTool }

func TodoActionable(item TodoItem) bool { return todo.Actionable(item) }

// PatchTodos and ReconcileTodos keep the original Go entry points for clients.
func PatchTodos(previous, updates []TodoItem) ([]TodoItem, error) {
	return todo.Patch(previous, updates)
}
func ReconcileTodos(previous, proposed []TodoItem) ([]TodoItem, error) {
	return todo.Reconcile(previous, proposed)
}
