// Module boundary keeps generated eval products outside the main application module.
module nekocode-evals

go 1.25.0

// Local experiment outputs can contain standalone Go projects.
ignore (
	./comparisons
	./runs
)
