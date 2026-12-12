package utils

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"
	"github.com/dop251/goja/ast"
)

const (
	defaultScriptExecTimeout = 3 * time.Second
	scriptCompileCacheMax    = 256
)

// ErrScriptTimeout 表示 JS 脚本执行超过允许的最大时长被强制中断。
var ErrScriptTimeout = errors.New("script execution timeout")

// ScriptExecTimeout 控制单次 JS 脚本执行超时时间（默认 3s，可在测试中调整）。
var ScriptExecTimeout = defaultScriptExecTimeout

var polyfillsProgram = goja.MustCompile("polyfills.js", polyfills, false)

type compiledScriptEntry struct {
	program       *goja.Program
	hasSubMod     bool
	hasFilterNode bool
}

type scriptCompileCache struct {
	mu      sync.RWMutex
	entries map[[32]byte]*compiledScriptEntry
	order   [][32]byte
}

var compiledScripts = &scriptCompileCache{
	entries: make(map[[32]byte]*compiledScriptEntry, 32),
}

func (c *scriptCompileCache) get(key [32]byte) (*compiledScriptEntry, bool) {
	c.mu.RLock()
	entry, ok := c.entries[key]
	c.mu.RUnlock()
	return entry, ok
}

func (c *scriptCompileCache) put(key [32]byte, entry *compiledScriptEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.entries[key]; exists {
		c.entries[key] = entry
		return
	}
	if len(c.entries) >= scriptCompileCacheMax && len(c.order) > 0 {
		oldest := c.order[0]
		c.order = c.order[1:]
		delete(c.entries, oldest)
	}
	c.entries[key] = entry
	c.order = append(c.order, key)
}

func (c *scriptCompileCache) reset() {
	c.mu.Lock()
	c.entries = make(map[[32]byte]*compiledScriptEntry, 32)
	c.order = nil
	c.mu.Unlock()
}

// ResetScriptCompileCacheForTest 清空脚本编译缓存（仅用于测试隔离）。
func ResetScriptCompileCacheForTest() {
	compiledScripts.reset()
}

func compileScriptCached(scriptContent string) (*compiledScriptEntry, error) {
	if strings.TrimSpace(scriptContent) == "" {
		return nil, fmt.Errorf("script content is empty")
	}
	key := sha256.Sum256([]byte(scriptContent))
	if cached, ok := compiledScripts.get(key); ok {
		return cached, nil
	}

	parsed, err := goja.Parse("script.js", scriptContent)
	if err != nil {
		return nil, fmt.Errorf("script compilation error: %w", err)
	}
	program, err := goja.CompileAST(parsed, false)
	if err != nil {
		return nil, fmt.Errorf("script compilation error: %w", err)
	}

	hasSubMod, hasFilterNode := inspectScriptCapabilities(parsed, scriptContent)
	entry := &compiledScriptEntry{
		program:       program,
		hasSubMod:     hasSubMod,
		hasFilterNode: hasFilterNode,
	}
	compiledScripts.put(key, entry)
	return entry, nil
}

// ValidateScriptSyntax 校验 JavaScript 脚本语法（使用 goja.Compile 前置编译校验，不执行脚本）。
func ValidateScriptSyntax(scriptContent string) error {
	_, err := compileScriptCached(scriptContent)
	return err
}

// ScriptHasFilterNode 检查脚本是否定义了 filterNode 函数（命中编译缓存，零 VM 启动）。
func ScriptHasFilterNode(scriptContent string) bool {
	entry, err := compileScriptCached(scriptContent)
	if err != nil {
		return false
	}
	return entry.hasFilterNode
}

// ScriptHasSubMod 检查脚本是否定义了 subMod 函数（命中编译缓存，零 VM 启动）。
func ScriptHasSubMod(scriptContent string) bool {
	entry, err := compileScriptCached(scriptContent)
	if err != nil {
		return false
	}
	return entry.hasSubMod
}

type scriptCapabilityScanner struct {
	hasSubMod     bool
	hasFilterNode bool
	dynamicGlobal bool
}

func (s *scriptCapabilityScanner) recordName(name string) {
	switch name {
	case "subMod":
		s.hasSubMod = true
	case "filterNode":
		s.hasFilterNode = true
	}
}

func (s *scriptCapabilityScanner) scanBindingTarget(target ast.BindingTarget) {
	if target == nil {
		return
	}
	switch t := target.(type) {
	case *ast.Identifier:
		s.recordName(string(t.Name))
	case *ast.ObjectPattern:
		for _, prop := range t.Properties {
			switch p := prop.(type) {
			case *ast.PropertyKeyed:
				if bt, ok := p.Value.(ast.BindingTarget); ok {
					s.scanBindingTarget(bt)
				}
			case *ast.PropertyShort:
				s.recordName(string(p.Name.Name))
			case *ast.SpreadElement:
				if bt, ok := p.Expression.(ast.BindingTarget); ok {
					s.scanBindingTarget(bt)
				}
			}
		}
	case *ast.ArrayPattern:
		for _, elem := range t.Elements {
			if bt, ok := elem.(ast.BindingTarget); ok {
				s.scanBindingTarget(bt)
			}
		}
		if t.Rest != nil {
			if bt, ok := t.Rest.(ast.BindingTarget); ok {
				s.scanBindingTarget(bt)
			}
		}
	}
}

func (s *scriptCapabilityScanner) scanStatement(stmt ast.Statement, topLevel bool) {
	if stmt == nil {
		return
	}
	switch st := stmt.(type) {
	case *ast.FunctionDeclaration:
		if topLevel && st.Function != nil && st.Function.Name != nil {
			s.recordName(string(st.Function.Name.Name))
		}
		if st.Function != nil && st.Function.Body != nil {
			s.scanStatement(st.Function.Body, false)
		}
	case *ast.VariableStatement:
		for _, binding := range st.List {
			if binding == nil {
				continue
			}
			if topLevel {
				s.scanBindingTarget(binding.Target)
			}
			s.scanExpression(binding.Initializer)
		}
	case *ast.LexicalDeclaration:
		for _, binding := range st.List {
			if binding == nil {
				continue
			}
			if topLevel {
				s.scanBindingTarget(binding.Target)
			}
			s.scanExpression(binding.Initializer)
		}
	case *ast.ExpressionStatement:
		s.scanExpression(st.Expression)
	case *ast.BlockStatement:
		for _, inner := range st.List {
			s.scanStatement(inner, topLevel)
		}
	case *ast.IfStatement:
		s.scanExpression(st.Test)
		s.scanStatement(st.Consequent, topLevel)
		s.scanStatement(st.Alternate, topLevel)
	case *ast.TryStatement:
		s.scanStatement(st.Body, topLevel)
		if st.Catch != nil {
			s.scanStatement(st.Catch.Body, topLevel)
		}
		s.scanStatement(st.Finally, topLevel)
	case *ast.ForStatement:
		if st.Initializer != nil {
			switch initNode := st.Initializer.(type) {
			case *ast.ForLoopInitializerVarDeclList:
				for _, b := range initNode.List {
					if b != nil {
						if topLevel {
							s.scanBindingTarget(b.Target)
						}
						s.scanExpression(b.Initializer)
					}
				}
			case *ast.ForLoopInitializerLexicalDecl:
				s.scanStatement(&initNode.LexicalDeclaration, topLevel)
			case *ast.ForLoopInitializerExpression:
				s.scanExpression(initNode.Expression)
			}
		}
		s.scanExpression(st.Test)
		s.scanExpression(st.Update)
		s.scanStatement(st.Body, topLevel)
	case *ast.ForInStatement:
		s.scanExpression(st.Source)
		s.scanStatement(st.Body, topLevel)
	case *ast.ForOfStatement:
		s.scanExpression(st.Source)
		s.scanStatement(st.Body, topLevel)
	case *ast.WhileStatement:
		s.scanExpression(st.Test)
		s.scanStatement(st.Body, topLevel)
	case *ast.DoWhileStatement:
		s.scanStatement(st.Body, topLevel)
		s.scanExpression(st.Test)
	case *ast.SwitchStatement:
		s.scanExpression(st.Discriminant)
		for _, clause := range st.Body {
			if clause == nil {
				continue
			}
			s.scanExpression(clause.Test)
			for _, bodyStmt := range clause.Consequent {
				s.scanStatement(bodyStmt, topLevel)
			}
		}
	case *ast.LabelledStatement:
		s.scanStatement(st.Statement, topLevel)
	case *ast.WithStatement:
		s.scanExpression(st.Object)
		s.scanStatement(st.Body, topLevel)
	case *ast.ReturnStatement:
		s.scanExpression(st.Argument)
	case *ast.ThrowStatement:
		s.scanExpression(st.Argument)
	}
}

func (s *scriptCapabilityScanner) scanExpression(expr ast.Expression) {
	if expr == nil {
		return
	}
	switch e := expr.(type) {
	case *ast.AssignExpression:
		switch left := e.Left.(type) {
		case *ast.Identifier:
			s.recordName(string(left.Name))
		case *ast.DotExpression:
			s.recordName(string(left.Identifier.Name))
			s.scanExpression(left.Left)
		case *ast.BracketExpression:
			if strLit, ok := left.Member.(*ast.StringLiteral); ok {
				s.recordName(string(strLit.Value))
			}
			s.scanExpression(left.Left)
			s.scanExpression(left.Member)
		default:
			s.scanExpression(e.Left)
		}
		s.scanExpression(e.Right)
	case *ast.CallExpression:
		s.detectDynamicGlobalCall(e)
		s.scanExpression(e.Callee)
		for _, arg := range e.ArgumentList {
			s.scanExpression(arg)
		}
	case *ast.NewExpression:
		if id, ok := e.Callee.(*ast.Identifier); ok && string(id.Name) == "Function" {
			s.dynamicGlobal = true
		}
		s.scanExpression(e.Callee)
		for _, arg := range e.ArgumentList {
			s.scanExpression(arg)
		}
	case *ast.FunctionLiteral:
		if e.Body != nil {
			s.scanStatement(e.Body, false)
		}
	case *ast.ArrowFunctionLiteral:
		if e.Body != nil {
			switch body := e.Body.(type) {
			case *ast.BlockStatement:
				s.scanStatement(body, false)
			case *ast.ExpressionBody:
				s.scanExpression(body.Expression)
			}
		}
	case *ast.SequenceExpression:
		for _, item := range e.Sequence {
			s.scanExpression(item)
		}
	case *ast.BinaryExpression:
		s.scanExpression(e.Left)
		s.scanExpression(e.Right)
	case *ast.UnaryExpression:
		s.scanExpression(e.Operand)
	case *ast.ConditionalExpression:
		s.scanExpression(e.Test)
		s.scanExpression(e.Consequent)
		s.scanExpression(e.Alternate)
	case *ast.DotExpression:
		s.scanExpression(e.Left)
	case *ast.BracketExpression:
		s.scanExpression(e.Left)
		s.scanExpression(e.Member)
	case *ast.ArrayLiteral:
		for _, item := range e.Value {
			s.scanExpression(item)
		}
	case *ast.ObjectLiteral:
		for _, prop := range e.Value {
			switch p := prop.(type) {
			case *ast.PropertyKeyed:
				s.scanExpression(p.Value)
			case *ast.SpreadElement:
				s.scanExpression(p.Expression)
			}
		}
	}
}

func (s *scriptCapabilityScanner) detectDynamicGlobalCall(call *ast.CallExpression) {
	switch callee := call.Callee.(type) {
	case *ast.Identifier:
		name := string(callee.Name)
		if name == "eval" || name == "Function" {
			s.dynamicGlobal = true
		}
	case *ast.DotExpression:
		if left, ok := callee.Left.(*ast.Identifier); ok && string(left.Name) == "Object" {
			method := string(callee.Identifier.Name)
			if method == "defineProperty" || method == "defineProperties" || method == "assign" {
				s.dynamicGlobal = true
			}
		}
	}
}

func inspectScriptCapabilities(prg *ast.Program, src string) (hasSubMod bool, hasFilterNode bool) {
	if prg == nil {
		return false, false
	}
	scanner := &scriptCapabilityScanner{}
	for _, decl := range prg.DeclarationList {
		if decl == nil {
			continue
		}
		for _, b := range decl.List {
			if b != nil {
				scanner.scanBindingTarget(b.Target)
			}
		}
	}
	for _, stmt := range prg.Body {
		scanner.scanStatement(stmt, true)
	}
	if scanner.dynamicGlobal {
		if strings.Contains(src, "subMod") {
			scanner.hasSubMod = true
		}
		if strings.Contains(src, "filterNode") {
			scanner.hasFilterNode = true
		}
	}
	return scanner.hasSubMod, scanner.hasFilterNode
}

func formatConsoleArgs(args []goja.Value) string {
	if len(args) == 0 {
		return ""
	}
	parts := make([]string, len(args))
	for i, arg := range args {
		switch {
		case arg == nil || goja.IsUndefined(arg):
			parts[i] = "undefined"
		case goja.IsNull(arg):
			parts[i] = "null"
		default:
			parts[i] = arg.String()
		}
	}
	return strings.Join(parts, " ")
}

func newScriptVM() (*goja.Runtime, error) {
	vm := goja.New()
	_ = vm.Set("console", map[string]any{
		"log": func(call goja.FunctionCall) goja.Value {
			Info("[JS] %s", formatConsoleArgs(call.Arguments))
			return goja.Undefined()
		},
		"info": func(call goja.FunctionCall) goja.Value {
			Info("[JS] %s", formatConsoleArgs(call.Arguments))
			return goja.Undefined()
		},
		"warn": func(call goja.FunctionCall) goja.Value {
			Warn("[JS] %s", formatConsoleArgs(call.Arguments))
			return goja.Undefined()
		},
		"error": func(call goja.FunctionCall) goja.Value {
			Error("[JS] %s", formatConsoleArgs(call.Arguments))
			return goja.Undefined()
		},
	})
	if _, err := vm.RunProgram(polyfillsProgram); err != nil {
		return nil, fmt.Errorf("polyfill injection error: %w", err)
	}
	return vm, nil
}

func startScriptTimeout(vm *goja.Runtime) *time.Timer {
	timeout := ScriptExecTimeout
	if timeout <= 0 {
		timeout = defaultScriptExecTimeout
	}
	return time.AfterFunc(timeout, func() {
		vm.Interrupt(ErrScriptTimeout)
	})
}

func wrapScriptError(prefix string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrScriptTimeout) {
		return fmt.Errorf("%s: %w", prefix, err)
	}
	var interrupted *goja.InterruptedError
	if errors.As(err, &interrupted) && interrupted.Value() == ErrScriptTimeout {
		return fmt.Errorf("%s: %w", prefix, ErrScriptTimeout)
	}
	return fmt.Errorf("%s: %w", prefix, err)
}

func describeScriptValue(v goja.Value) string {
	switch {
	case v == nil:
		return "nil"
	case goja.IsUndefined(v):
		return "undefined"
	case goja.IsNull(v):
		return "null"
	default:
		return fmt.Sprintf("%T", v.Export())
	}
}

// RunScript executes a JavaScript script with the given input and client type.
// The script is expected to define a function `subMod(input, clientType)` that returns a string.
func RunScript(scriptContent string, input string, clientType string) (string, error) {
	compiled, err := compileScriptCached(scriptContent)
	if err != nil {
		return "", err
	}
	if !compiled.hasSubMod {
		return "", fmt.Errorf("subMod function not found in script")
	}

	vm, err := newScriptVM()
	if err != nil {
		return "", err
	}
	timer := startScriptTimeout(vm)
	defer timer.Stop()

	if _, err = vm.RunProgram(compiled.program); err != nil {
		return "", wrapScriptError("script execution error", err)
	}

	mainFn, ok := goja.AssertFunction(vm.Get("subMod"))
	if !ok {
		return "", fmt.Errorf("subMod function not found in script")
	}

	result, err := mainFn(goja.Undefined(), vm.ToValue(input), vm.ToValue(clientType))
	if err != nil {
		return "", wrapScriptError("script execution error", err)
	}

	if result == nil || goja.IsUndefined(result) || goja.IsNull(result) {
		return "", fmt.Errorf("subMod must return a string, got %s", describeScriptValue(result))
	}
	exported := result.Export()
	str, ok := exported.(string)
	if !ok {
		return "", fmt.Errorf("subMod must return a string, got %T", exported)
	}

	return str, nil
}

// RunNodeFilterScript executes a JavaScript script to filter nodes.
// The script is expected to define a function `filterNode(nodes, clientType)` that returns a modified nodes array.
func RunNodeFilterScript(scriptContent string, nodesJSON []byte, clientType string) ([]byte, error) {
	compiled, err := compileScriptCached(scriptContent)
	if err != nil {
		return nil, err
	}
	if !compiled.hasFilterNode {
		return nil, fmt.Errorf("filterNode function not found in script")
	}

	vm, err := newScriptVM()
	if err != nil {
		return nil, err
	}
	timer := startScriptTimeout(vm)
	defer timer.Stop()

	if _, err = vm.RunProgram(compiled.program); err != nil {
		return nil, wrapScriptError("script execution error", err)
	}

	filterFn, ok := goja.AssertFunction(vm.Get("filterNode"))
	if !ok {
		return nil, fmt.Errorf("filterNode function not found in script")
	}

	var nodes any
	if err := json.Unmarshal(nodesJSON, &nodes); err != nil {
		return nil, fmt.Errorf("failed to unmarshal nodes: %w", err)
	}

	result, err := filterFn(goja.Undefined(), vm.ToValue(nodes), vm.ToValue(clientType))
	if err != nil {
		return nil, wrapScriptError("script execution error", err)
	}

	if result == nil || goja.IsUndefined(result) || goja.IsNull(result) {
		return nil, fmt.Errorf("filterNode must return an array, got %s", describeScriptValue(result))
	}
	resNodes := result.Export()
	if resNodes == nil {
		return nil, fmt.Errorf("filterNode must return an array, got nil")
	}
	val := reflect.ValueOf(resNodes)
	if val.Kind() != reflect.Slice && val.Kind() != reflect.Array {
		return nil, fmt.Errorf("filterNode must return an array, got %T", resNodes)
	}
	if val.Kind() == reflect.Slice && val.IsNil() {
		return []byte("[]"), nil
	}

	newJSON, err := json.Marshal(resNodes)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal result: %w", err)
	}

	return newJSON, nil
}

const polyfills = `
if (!String.prototype.includes) {
  String.prototype.includes = function(search, start) {
    if (typeof start !== 'number') {
      start = 0;
    }
    if (start + search.length > this.length) {
      return false;
    } else {
      return this.indexOf(search, start) !== -1;
    }
  };
}

if (!String.prototype.startsWith) {
  String.prototype.startsWith = function(searchString, position) {
    position = position || 0;
    return this.substr(position, searchString.length) === searchString;
  };
}

if (!String.prototype.endsWith) {
  String.prototype.endsWith = function(searchString, position) {
    var subjectString = this.toString();
    if (typeof position !== 'number' || !isFinite(position) || Math.floor(position) !== position || position > subjectString.length) {
      position = subjectString.length;
    }
    position -= searchString.length;
    var lastIndex = subjectString.lastIndexOf(searchString, position);
    return lastIndex !== -1 && lastIndex === position;
  };
}

if (!String.prototype.padStart) {
    String.prototype.padStart = function padStart(targetLength, padString) {
        targetLength = targetLength >> 0; //truncate if number, or convert non-number to 0;
        padString = String(typeof padString !== 'undefined' ? padString : ' ');
        if (this.length >= targetLength) {
            return String(this);
        } else {
            targetLength = targetLength - this.length;
            if (targetLength > padString.length) {
                padString += padString.repeat(targetLength / padString.length); //append to original to ensure we are longer than needed
            }
            return padString.slice(0, targetLength) + String(this);
        }
    };
}

if (!String.prototype.padEnd) {
    String.prototype.padEnd = function padEnd(targetLength, padString) {
        targetLength = targetLength >> 0; //floor if number or convert non-number to 0;
        padString = String(typeof padString !== 'undefined' ? padString : ' ');
        if (this.length > targetLength) {
            return String(this);
        } else {
            targetLength = targetLength - this.length;
            if (targetLength > padString.length) {
                padString += padString.repeat(targetLength / padString.length); //append to original to ensure we are longer than needed
            }
            return String(this) + padString.slice(0, targetLength);
        }
    };
}

if (!Array.prototype.find) {
  Object.defineProperty(Array.prototype, 'find', {
    value: function(predicate) {
      if (this == null) {
        throw new TypeError('"this" is null or not defined');
      }
      var o = Object(this);
      var len = o.length >>> 0;
      if (typeof predicate !== 'function') {
        throw new TypeError('predicate must be a function');
      }
      var thisArg = arguments[1];
      var k = 0;
      while (k < len) {
        var kValue = o[k];
        if (predicate.call(thisArg, kValue, k, o)) {
          return kValue;
        }
        k++;
      }
      return undefined;
    },
    configurable: true,
    writable: true
  });
}

if (!Array.prototype.findIndex) {
  Object.defineProperty(Array.prototype, 'findIndex', {
    value: function(predicate) {
      if (this == null) {
        throw new TypeError('"this" is null or not defined');
      }
      var o = Object(this);
      var len = o.length >>> 0;
      if (typeof predicate !== 'function') {
        throw new TypeError('predicate must be a function');
      }
      var thisArg = arguments[1];
      var k = 0;
      while (k < len) {
        var kValue = o[k];
        if (predicate.call(thisArg, kValue, k, o)) {
          return k;
        }
        k++;
      }
      return -1;
    },
    configurable: true,
    writable: true
  });
}

if (!Array.prototype.includes) {
  Object.defineProperty(Array.prototype, 'includes', {
    value: function(searchElement, fromIndex) {
      if (this == null) {
        throw new TypeError('"this" is null or not defined');
      }
      var o = Object(this);
      var len = o.length >>> 0;
      if (len === 0) {
        return false;
      }
      var n = fromIndex | 0;
      var k = Math.max(n >= 0 ? n : len - Math.abs(n), 0);
      while (k < len) {
        if (o[k] === searchElement) {
          return true;
        }
        k++;
      }
      return false;
    }
  });
}

if (!Array.from) {
  Array.from = (function () {
    var toStr = Object.prototype.toString;
    var isCallable = function (fn) {
      return typeof fn === 'function' || toStr.call(fn) === '[object Function]';
    };
    var toInteger = function (value) {
      var number = Number(value);
      if (isNaN(number)) { return 0; }
      if (number === 0 || !isFinite(number)) { return number; }
      return (number > 0 ? 1 : -1) * Math.floor(Math.abs(number));
    };
    var maxSafeInteger = Math.pow(2, 53) - 1;
    var toLength = function (value) {
      var len = toInteger(value);
      return Math.min(Math.max(len, 0), maxSafeInteger);
    };

    // The length property of the from method is 1.
    return function from(arrayLike/*, mapFn, thisArg */) {
      // 1. Let C be the this value.
      var C = this;

      // 2. Let items be ToObject(arrayLike).
      var items = Object(arrayLike);

      // 3. ReturnIfAbrupt(items).
      if (arrayLike == null) {
        throw new TypeError('Array.from requires an array-like object - not null or undefined');
      }

      // 4. If mapfn is undefined, then let mapping be false.
      var mapFn = arguments.length > 1 ? arguments[1] : undefined;
      var T;
      if (typeof mapFn !== 'undefined') {
        // 5. else
        // 5. a If IsCallable(mapfn) is false, throw a TypeError exception.
        if (!isCallable(mapFn)) {
          throw new TypeError('Array.from: when provided, the second argument must be a function');
        }

        // 5. b. If thisArg was supplied, let T be thisArg; else let T be undefined.
        if (arguments.length > 2) {
          T = arguments[2];
        }
      }

      // 10. Let lenValue be Get(items, "length").
      // 11. Let len be ToLength(lenValue).
      var len = toLength(items.length);

      // 13. If IsConstructor(C) is true, then
      // 13. a. Let A be the result of calling the [[Construct]] internal method 
      // of C with an argument list containing the single item len.
      // 14. a. Else, Let A be ArrayCreate(len).
      var A = isCallable(C) ? Object(new C(len)) : new Array(len);

      // 16. Let k be 0.
      var k = 0;
      // 17. Repeat, while k < len… (also steps a - h)
      var kValue;
      while (k < len) {
        kValue = items[k];
        if (mapFn) {
          A[k] = typeof T === 'undefined' ? mapFn(kValue, k) : mapFn.call(T, kValue, k);
        } else {
          A[k] = kValue;
        }
        k += 1;
      }
      // 18. Let putStatus be Put(A, "length", len, true).
      A.length = len;
      // 20. Return A.
      return A;
    };
  }());
}

if (typeof Object.assign != 'function') {
  Object.assign = function(target) {
    'use strict';
    if (target == null) {
      throw new TypeError('Cannot convert undefined or null to object');
    }
    target = Object(target);
    for (var index = 1; index < arguments.length; index++) {
      var source = arguments[index];
      if (source != null) {
        for (var key in source) {
          if (Object.prototype.hasOwnProperty.call(source, key)) {
            target[key] = source[key];
          }
        }
      }
    }
    return target;
  };
}

if (!Object.values) {
    Object.values = function(obj) {
        if (obj !== Object(obj))
            throw new TypeError('Object.values called on a non-object');
        var val = [], key;
        for (key in obj) {
            if (Object.prototype.hasOwnProperty.call(obj, key)) {
                val.push(obj[key]);
            }
        }
        return val;
    };
}

if (!Object.entries) {
    Object.entries = function(obj) {
        if (obj !== Object(obj))
            throw new TypeError('Object.entries called on a non-object');
        var val = [], key;
        for (key in obj) {
            if (Object.prototype.hasOwnProperty.call(obj, key)) {
                val.push([key, obj[key]]);
            }
        }
        return val;
    };
}
`
