package mailer

import (
	"sort"
	"strings"
	textt "text/template"
	"text/template/parse"
)

// A value a template prints and was not given. html/template prints nothing
// for it; text/template would write "<no value>" into the subject and the
// plain text, so those are made to print nothing too (printMissingAsNothing).
// A scheduled send is held to more: one that lacks a value is refused
// (missingVariables).

const orNothingFunc = "_or_nothing"

func orNothing(v any) any {
	if v == nil {
		return ""
	}
	return v
}

// printMissingAsNothing ends every action of t that prints with orNothing, as
// html/template ends its own with an escaper. Conditions, ranges and
// assignments still see a missing value as missing.
func printMissingAsNothing(t *textt.Template) {
	t.Funcs(textt.FuncMap{orNothingFunc: orNothing})
	for _, defined := range t.Templates() {
		if defined.Tree != nil {
			endActions(defined.Tree, defined.Tree.Root)
		}
	}
}

func endActions(tree *parse.Tree, node parse.Node) {
	branch := func(b *parse.BranchNode) {
		endActions(tree, b.List)
		endActions(tree, b.ElseList)
	}
	switch n := node.(type) {
	case *parse.ListNode:
		if n == nil {
			return
		}
		for _, child := range n.Nodes {
			endActions(tree, child)
		}
	case *parse.ActionNode:
		if len(n.Pipe.Decl) > 0 {
			return
		}
		name := parse.NewIdentifier(orNothingFunc).SetTree(tree).SetPos(n.Pipe.Pos)
		n.Pipe.Cmds = append(n.Pipe.Cmds, &parse.CommandNode{NodeType: parse.NodeCommand, Pos: n.Pipe.Pos, Args: []parse.Node{name}})
	case *parse.IfNode:
		branch(&n.BranchNode)
	case *parse.RangeNode:
		branch(&n.BranchNode)
	case *parse.WithNode:
		branch(&n.BranchNode)
	}
}

// givenByMailer are the variables every recipient's mail has from the mailer.
var givenByMailer = map[string]bool{"Email": true, "FullName": true, "UnsubscribeUrl": true}

// missingVariables names, sorted, what vars lacks for a mail: a variable its
// subject or HTML references (ReferencedVariables, the rule the panel builds
// its form by) that is not there or null, and one of required that is empty.
// An empty text is a value: a field its sender left empty is sent so.
func missingVariables(subject, html string, vars map[string]interface{}, required []string) ([]string, error) {
	missing := map[string]bool{}
	for _, part := range []string{subject, html} {
		names, err := ReferencedVariables(part)
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			if vars[name] == nil {
				missing[name] = true
			}
		}
	}
	for _, name := range required {
		text, isText := vars[name].(string)
		if vars[name] == nil || isText && strings.TrimSpace(text) == "" {
			missing[name] = true
		}
	}
	var names []string
	for name := range missing {
		if !givenByMailer[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names, nil
}
