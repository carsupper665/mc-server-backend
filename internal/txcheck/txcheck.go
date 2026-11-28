package txcheck

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/cfg"
	"golang.org/x/tools/go/types/typeutil"
)

const commonPath = "go-backend/common"

var Analyzer = &analysis.Analyzer{
	Name: "txcheck",
	Doc:  "check that transactions are committed or rolled back",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch fn := node.(type) {
			case *ast.FuncDecl:
				checkFunction(pass, fn.Type, fn.Body)
			case *ast.FuncLit:
				checkFunction(pass, fn.Type, fn.Body)
			}
			return true
		})
	}
	return nil, nil
}

func checkFunction(pass *analysis.Pass, fn *ast.FuncType, body *ast.BlockStmt) {
	if body == nil {
		return
	}
	info := pass.TypesInfo
	graph := cfg.New(body, func(call *ast.CallExpr) bool {
		return !isPanic(info, call)
	})

	conditions := make(map[ast.Expr]bool)
	captured := make(map[types.Object]bool)
	ast.Inspect(body, func(node ast.Node) bool {
		switch stmt := node.(type) {
		case *ast.FuncLit:
			// The closure can capture tx before the assignment from NewTx.
			for node := range ast.Preorder(stmt.Body) {
				if id, ok := node.(*ast.Ident); ok {
					captured[info.Uses[id]] = true
				}
			}
			return false
		case *ast.IfStmt:
			conditions[stmt.Cond] = true
		case *ast.ForStmt:
			conditions[stmt.Cond] = true
		case *ast.SwitchStmt:
			if stmt.Tag == nil {
				for _, clause := range stmt.Body.List {
					for _, expr := range clause.(*ast.CaseClause).List {
						conditions[expr] = true
					}
				}
			}
		}
		return true
	})

	for _, block := range graph.Blocks {
		if !block.Live {
			continue
		}
		for index, node := range block.Nodes {
			lhs, rhs := assignment(node)
			if len(lhs) != 2 || len(rhs) != 1 || !isNewTx(info, rhs[0]) {
				if expr := discardedCall(node); isNewTx(info, expr) {
					pass.Reportf(expr.Pos(), "common.NewTx discards the transaction")
				}
				continue
			}
			id, ok := ast.Unparen(lhs[0]).(*ast.Ident)
			if !ok {
				continue // Stored directly in a field, index, or pointer.
			}
			if id.Name == "_" {
				pass.Reportf(id.Pos(), "common.NewTx discards the transaction in _")
				continue
			}
			tx := info.ObjectOf(id)
			if captured[tx] || !info.Scopes[fn].Contains(tx.Pos()) {
				continue
			}
			errVar := objectOf(info, lhs[1])
			ret := findReturn(info, conditions, block, index+1, tx, errVar, returnsNamedTx(info, fn, tx))
			if ret != nil {
				pos := pass.Fset.Position(ret.Pos())
				pass.Reportf(id.Pos(), "common.NewTx may reach return without calling Commit or Rollback (line %d)", pos.Line)
			}
		}
	}
}

func isPanic(info *types.Info, expr ast.Expr) bool {
	call, ok := ast.Unparen(expr).(*ast.CallExpr)
	return ok && typeutil.Callee(info, call) == types.Universe.Lookup("panic")
}

func isNewTx(info *types.Info, expr ast.Expr) bool {
	call, ok := ast.Unparen(expr).(*ast.CallExpr)
	if !ok {
		return false
	}
	callee := typeutil.StaticCallee(info, call)
	return callee != nil && callee.Name() == "NewTx" && callee.Pkg().Path() == commonPath &&
		callee.Type().(*types.Signature).Recv() == nil
}

func assignment(node ast.Node) (lhs, rhs []ast.Expr) {
	switch stmt := node.(type) {
	case *ast.AssignStmt:
		return stmt.Lhs, stmt.Rhs
	case *ast.ValueSpec:
		lhs = make([]ast.Expr, len(stmt.Names))
		for i, name := range stmt.Names {
			lhs[i] = name
		}
		return lhs, stmt.Values
	}
	return nil, nil
}

func discardedCall(node ast.Node) ast.Expr {
	switch stmt := node.(type) {
	case *ast.ExprStmt:
		return stmt.X
	case *ast.DeferStmt:
		return stmt.Call
	case *ast.GoStmt:
		return stmt.Call
	}
	return nil
}

func objectOf(info *types.Info, expr ast.Expr) types.Object {
	if id, ok := ast.Unparen(expr).(*ast.Ident); ok && id.Name != "_" {
		return info.ObjectOf(id)
	}
	return nil
}

func returnsNamedTx(info *types.Info, fn *ast.FuncType, tx types.Object) bool {
	if fn.Results != nil {
		for _, result := range fn.Results.List {
			for _, name := range result.Names {
				if info.Defs[name] == tx {
					return true
				}
			}
		}
	}
	return false
}

func findReturn(info *types.Info, conditions map[ast.Expr]bool, start *cfg.Block, index int, tx, errVar types.Object, namedTx bool) *ast.ReturnStmt {
	type visit struct {
		block    *cfg.Block
		newTxErr types.Object
	}
	seen := make(map[visit]bool)
	var missing *ast.ReturnStmt
	// An escape on any path stops tracking this transaction altogether.
	var escapes func(*cfg.Block, int, types.Object) bool
	escapes = func(block *cfg.Block, index int, newTxErr types.Object) bool {
		if index == 0 {
			key := visit{block, newTxErr}
			if seen[key] {
				return false
			}
			seen[key] = true
		}
		for _, node := range block.Nodes[index:] {
			if stmt, ok := node.(*ast.ExprStmt); ok && isPanic(info, stmt.X) {
				return false
			}
			closed, escaped := txUse(info, node, tx)
			if escaped {
				return true
			}
			if closed {
				return false
			}
			if ret, ok := node.(*ast.ReturnStmt); ok {
				if namedTx && len(ret.Results) == 0 {
					return true
				}
				missing = ret
			}
			if stmt, ok := node.(*ast.AssignStmt); ok && newTxErr != nil {
				for _, lhs := range stmt.Lhs {
					if objectOf(info, lhs) == newTxErr {
						newTxErr = nil
						break
					}
				}
			}
		}
		failed := errorBranch(info, conditions, block, newTxErr)
		for _, next := range block.Succs {
			if next != failed && escapes(next, 0, newTxErr) {
				return true
			}
		}
		return false
	}
	if escapes(start, index, errVar) {
		return nil
	}
	return missing
}

// errorBranch identifies the branch on which NewTx returned an error.
func errorBranch(info *types.Info, conditions map[ast.Expr]bool, block *cfg.Block, errVar types.Object) *cfg.Block {
	if errVar == nil || len(block.Succs) != 2 || len(block.Nodes) == 0 {
		return nil
	}
	expr, ok := block.Nodes[len(block.Nodes)-1].(ast.Expr)
	if !ok || !conditions[expr] {
		return nil
	}
	cmp, ok := ast.Unparen(expr).(*ast.BinaryExpr)
	if !ok || (cmp.Op != token.NEQ && cmp.Op != token.EQL) {
		return nil
	}
	nilObj := types.Universe.Lookup("nil")
	x, y := objectOf(info, cmp.X), objectOf(info, cmp.Y)
	if (x == errVar && y == nilObj) || (y == errVar && x == nilObj) {
		if cmp.Op == token.NEQ {
			return block.Succs[0]
		}
		return block.Succs[1]
	}
	return nil
}

func txUse(info *types.Info, node ast.Node, tx types.Object) (closed, escaped bool) {
	value := func(expr ast.Expr) bool {
		switch expr := ast.Unparen(expr).(type) {
		case *ast.UnaryExpr:
			return expr.Op == token.AND && objectOf(info, expr.X) == tx
		case *ast.StarExpr:
			return objectOf(info, expr.X) == tx
		case *ast.SelectorExpr:
			sel := info.Selections[expr]
			return sel != nil && sel.Kind() == types.MethodVal && objectOf(info, expr.X) == tx
		default:
			return objectOf(info, expr) == tx
		}
	}
	checkValue := func(expr ast.Expr) {
		escaped = escaped || value(expr)
	}

	lhs, rhs := assignment(node)
	if len(lhs) == len(rhs) {
		for i, expr := range rhs {
			id, ok := ast.Unparen(lhs[i]).(*ast.Ident)
			if !ok || (id.Name != "_" && info.ObjectOf(id) != tx) {
				checkValue(expr)
			}
		}
	}
	var asyncCall *ast.CallExpr
	switch stmt := node.(type) {
	case *ast.DeferStmt:
		asyncCall = stmt.Call
	case *ast.GoStmt:
		asyncCall = stmt.Call
	case *ast.ReturnStmt:
		for _, result := range stmt.Results {
			checkValue(result)
		}
	case *ast.SendStmt:
		checkValue(stmt.Value)
	}

	ast.Inspect(node, func(child ast.Node) bool {
		if escaped {
			return false
		}
		switch expr := child.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CompositeLit:
			for _, elem := range expr.Elts {
				if pair, ok := elem.(*ast.KeyValueExpr); ok {
					checkValue(pair.Key)
					checkValue(pair.Value)
				} else {
					checkValue(elem)
				}
			}
		case *ast.CallExpr:
			if sel, ok := ast.Unparen(expr.Fun).(*ast.SelectorExpr); ok && value(sel) &&
				(sel.Sel.Name == "Commit" || sel.Sel.Name == "Rollback") {
				closed = closed || expr != asyncCall
			}
			if !info.Types[expr.Fun].IsType() {
				for _, arg := range expr.Args {
					checkValue(arg)
				}
			}
		}
		return true
	})
	return closed, escaped
}
