package main

// Words that several commands share: command names, output formats and the keys of the rows they print.
const (
	verbList = "list"

	formatTable = "table"
	formatJSON  = "json"
	formatWide  = "wide"

	fieldName      = "name"
	fieldServer    = "server"
	fieldProject   = "project"
	fieldFormat    = "format"
	fieldStatus    = "status"
	fieldAttempt   = "attempt"
	fieldCreatedAt = "created_at"
	fieldTarget    = "target"
	fieldMessage   = "message"
	fieldContext   = "context"
	fieldRunID     = "run_id"

	kindJob      = "job"
	kindWorkflow = "workflow"
	kindStep     = "step"
)
