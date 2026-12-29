package handlers

import (
	"slices"
	textt "text/template"
	"text/template/parse"

	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/push"
)

// The inbox text of a type that goes by push stands on a lock screen too, for
// anyone near the phone. It reads only the fields below: no Ticket code or
// link, no reason or note, no person's name (docs/push.md).

// lockScreenFields are the fields such a text may read, whatever the type.
// skynotify-frontend offers its operators the same ones.
var lockScreenFields = map[string]bool{
	"EventId": true, "EventName": true, "EventDate": true, "EventStart": true, "StartsAt": true, "EndsAt": true, "Venue": true,
	"NewStartsAt": true, "NewEndsAt": true, "NewVenue": true, "ChangeSummary": true, "ChangedFields": true, "CancelledBy": true,
	"TeamName": true, "OwnerTeam": true, "Items": true, "Title": true,
}

// lockScreenTypeFields are a type's own besides them: an event.message is its
// text, and the phone shows a preview of it. The others say which of a few
// things happened, or name a Group, an app, its role or an award.
var lockScreenTypeFields = map[string][]string{
	"event.message":            {"Message"},
	"club.team-membership":     {"Action", "Role"},
	"club.role-membership":     {"GroupName", "Action"},
	"club.group-membership":    {"GroupName", "Action"},
	"club.app-role":            {"AppName", "RoleName", "Action"},
	"club.management-term":     {"Notice", "Self", "Count", "GroupName"},
	"account.security-alert":   {"EventTitle"},
	"core.award-certificate":   {"AwardName", "CompetitionName"},
	"core.certificate-revoked": {"AwardName"},
}

// lockScreenLinkFields are what a type's link alone may read: the phone opens
// it and does not show it. A certificate's Serial is in the inbox item's link
// alone; the push has another (internal/push, numbered).
var lockScreenLinkFields = map[string][]string{
	"club.management-term":     {"GroupId"},
	"core.certificate":         {"Serial"},
	"core.award-certificate":   {"Serial"},
	"core.certificate-revoked": {"Serial"},
	"team.task.assigned":       {"TeamId", "TeamTaskId"},
	"team.task.returned":       {"TeamId", "TeamTaskId"},
	"team.task.reviewed":       {"TeamId", "TeamTaskId"},
	"team.task.due-soon":       {"TeamId", "TeamTaskId"},
	"team.task.changed":        {"TeamId", "TeamTaskId"},
}

// lockScreenRecords holds the allowed fields that are lists of records: a
// record has fields a phone may not show (a feedback form's personal link).
var lockScreenRecords = map[string]bool{"Items": true}

// lockScreenProblems says of each field of an inbox text the first thing in
// it a phone may not show; empty when the type may go by push with it.
func lockScreenProblems(key string, text database.NotificationTypeInbox) []InboxTextProblem {
	var problems []InboxTextProblem
	for _, field := range []struct{ name, text string }{{"title", text.Title}, {"summary", text.Summary}, {"link", text.Link}} {
		// The phone shows a fixed sentence in the summary's place.
		if field.name == "summary" && push.FixedBody(key) != "" {
			continue
		}
		allowed := lockScreenTypeFields[key]
		if field.name == "link" {
			allowed = slices.Concat(allowed, lockScreenLinkFields[key])
		}
		tmpl, err := textt.New(field.name).Parse(field.text)
		if err != nil {
			problems = append(problems, InboxTextProblem{Field: field.name, Code: "syntax"})
			continue
		}
		if tmpl.Tree == nil {
			continue
		}
		if refused := lockScreenRefusal(allowed, tmpl.Tree.Root); refused != "" {
			problems = append(problems, InboxTextProblem{Field: field.name, Code: "not_allowed", Name: refused})
		}
	}
	return problems
}

// lockScreenRefusal names what a text may not show: a field that is not
// allowed, or a value that holds such fields (the notification's data, an
// item) used as a whole.
func lockScreenRefusal(allowed []string, root *parse.ListNode) string {
	walk := lockScreenWalk{allowed: allowed, vars: map[string]lockScreenValue{}}
	for {
		// A variable a loop sets at its end is read at its start the next
		// time around, so the text is read until no more is learnt of any.
		known := len(walk.vars)
		walk.refused = ""
		walk.node(root, lockScreenValue{name: ".", kind: record})
		if walk.refused != "" || len(walk.vars) == known {
			return walk.refused
		}
	}
}

type valueKind int

const (
	// plain is a value a text may print.
	plain valueKind = iota
	// record has fields that may not be shown.
	record
	// records is a list of them.
	records
)

// lockScreenValue is what an expression gives, and how the text names it.
type lockScreenValue struct {
	name string
	kind valueKind
}

type lockScreenWalk struct {
	// allowed are the fields it may read besides lockScreenFields.
	allowed []string
	// vars are the variables that hold a record or a list of them, once
	// anywhere in the text.
	vars    map[string]lockScreenValue
	refused string
}

func (w *lockScreenWalk) refuse(name string) {
	if w.refused == "" {
		w.refused = name
	}
}

// shown refuses a value that is more than a plain one.
func (w *lockScreenWalk) shown(v lockScreenValue) {
	if v.kind != plain {
		w.refuse(v.name)
	}
}

func (w *lockScreenWalk) set(name string, v lockScreenValue) {
	if v.kind != plain {
		w.vars[name] = lockScreenValue{name: name, kind: v.kind}
	}
}

func (w *lockScreenWalk) node(node parse.Node, dot lockScreenValue) {
	switch n := node.(type) {
	case nil, *parse.TextNode, *parse.CommentNode, *parse.BreakNode, *parse.ContinueNode:
	case *parse.ListNode:
		if n == nil {
			return
		}
		for _, child := range n.Nodes {
			w.node(child, dot)
		}
	case *parse.ActionNode:
		value := w.pipe(n.Pipe, dot)
		if len(n.Pipe.Decl) == 0 {
			w.shown(value)
		}
	case *parse.IfNode:
		// Only whether it is empty.
		w.pipe(n.Pipe, dot)
		w.node(n.List, dot)
		w.node(n.ElseList, dot)
	case *parse.WithNode:
		value := w.pipe(n.Pipe, dot)
		value.name = "."
		w.node(n.List, value)
		w.node(n.ElseList, dot)
	case *parse.RangeNode:
		item := lockScreenValue{name: ".", kind: plain}
		if value := w.commands(n.Pipe, dot); value.kind != plain {
			item.kind = record
		}
		// The last variable is the item; one before it is its index.
		if vars := n.Pipe.Decl; len(vars) > 0 {
			w.set(vars[len(vars)-1].Ident[0], item)
		}
		w.node(n.List, item)
		w.node(n.ElseList, dot)
	default:
		// Nothing else is in a text checkInboxTextActions lets through.
		w.refuse(node.String())
	}
}

// pipe is commands, with the variables it declares or sets.
func (w *lockScreenWalk) pipe(pipe *parse.PipeNode, dot lockScreenValue) lockScreenValue {
	value := w.commands(pipe, dot)
	for _, variable := range pipe.Decl {
		w.set(variable.Ident[0], value)
	}
	return value
}

func (w *lockScreenWalk) commands(pipe *parse.PipeNode, dot lockScreenValue) lockScreenValue {
	var value lockScreenValue
	for i, command := range pipe.Cmds {
		// {{index . "Name"}} is .Name, for a field that may be missing.
		if name := indexedField(command); i == 0 && name != "" && w.allows(name) {
			value = w.fields([]string{name})
			continue
		}
		var args []lockScreenValue
		function, isFunction := command.Args[0].(*parse.IdentifierNode)
		for _, arg := range command.Args {
			if arg != parse.Node(function) {
				args = append(args, w.value(arg, dot))
			}
		}
		if i > 0 {
			args = append(args, value)
		}
		if isFunction {
			value = w.call(function.Ident, args)
			continue
		}
		value = args[0]
		for _, arg := range args[1:] {
			w.shown(arg)
		}
	}
	return value
}

// indexedField is the field of the notification's data that index reads by a
// name written out; empty for any other command.
func indexedField(command *parse.CommandNode) string {
	if len(command.Args) != 3 {
		return ""
	}
	function, isFunction := command.Args[0].(*parse.IdentifierNode)
	name, isText := command.Args[2].(*parse.StringNode)
	if !isFunction || function.Ident != "index" || !isText {
		return ""
	}
	if of, ok := command.Args[1].(*parse.VariableNode); !ok || len(of.Ident) != 1 || of.Ident[0] != "$" {
		if _, dot := command.Args[1].(*parse.DotNode); !dot {
			return ""
		}
	}
	return name.Text
}

// call is what a function gives of its arguments (inboxTextFunctions).
func (w *lockScreenWalk) call(function string, args []lockScreenValue) lockScreenValue {
	switch function {
	case "len", "not":
		return lockScreenValue{}
	case "and", "or":
		// One of them, as it is.
		if i := slices.IndexFunc(args, func(v lockScreenValue) bool { return v.kind != plain }); i >= 0 {
			return args[i]
		}
		return lockScreenValue{}
	case "index":
		// An item of a list; a record's field would go by a name in a string.
		if len(args) > 0 && args[0].kind == records {
			item := lockScreenValue{name: args[0].name, kind: record}
			for _, arg := range args[1:] {
				w.shown(arg)
			}
			if len(args) > 2 {
				w.refuse(item.name)
			}
			return item
		}
	}
	for _, arg := range args {
		w.shown(arg)
	}
	return lockScreenValue{}
}

func (w *lockScreenWalk) value(node parse.Node, dot lockScreenValue) lockScreenValue {
	switch n := node.(type) {
	case *parse.DotNode:
		return dot
	case *parse.FieldNode:
		return w.fields(n.Ident)
	case *parse.VariableNode:
		if len(n.Ident) > 1 {
			return w.fields(n.Ident[1:])
		}
		if n.Ident[0] == "$" {
			return lockScreenValue{name: "$", kind: record}
		}
		return w.vars[n.Ident[0]]
	case *parse.ChainNode:
		w.value(n.Node, dot)
		return w.fields(n.Field)
	case *parse.PipeNode:
		return w.pipe(n, dot)
	case *parse.StringNode, *parse.NumberNode, *parse.BoolNode, *parse.NilNode:
		return lockScreenValue{}
	}
	w.refuse(node.String())
	return lockScreenValue{}
}

func (w *lockScreenWalk) allows(name string) bool {
	return lockScreenFields[name] || slices.Contains(w.allowed, name)
}

// fields is the value .A.B reads: every name of it must be allowed.
func (w *lockScreenWalk) fields(names []string) lockScreenValue {
	for _, name := range names {
		if !w.allows(name) {
			w.refuse(name)
			return lockScreenValue{}
		}
	}
	if last := names[len(names)-1]; lockScreenRecords[last] {
		return lockScreenValue{name: last, kind: records}
	}
	return lockScreenValue{}
}
