package larabug

import (
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
)

// The most frames a report carries. A runaway recursion is thousands of
// frames deep, and the first hundred say all there is to say.
const maxFrames = 100

// frame is one function call on the stack.
type frame struct {
	// Function is the function's name as Go prints it, such as
	// github.com/acme/shop/orders.(*Service).Hold.
	Function string
	// File is the file as it is shown: relative to the main module's root
	// for the application's own code, module@version/path for a dependency,
	// and relative to GOROOT/src for the standard library.
	File string
	// Path is the file as the binary knows it, for reading the source.
	Path  string
	Line  int
	InApp bool
}

// callers takes the program counters of the stack, skipping `skip` frames
// above the caller of callers. Cheap: names and files are only looked up on
// the SDK's goroutine.
func callers(skip int) []uintptr {
	pcs := make([]uintptr, maxFrames+20)
	n := runtime.Callers(skip+2, pcs)
	return pcs[:n]
}

// modules is what the SDK knows of the binary's modules, read once.
type modules struct {
	main string
	// deps are the dependencies' module paths with their versions, longest
	// path first, so the longest prefix of a function wins.
	deps []moduleVersion
}

type moduleVersion struct {
	path, version string
}

var (
	binaryModules     modules
	binaryModulesOnce sync.Once
)

func loadModules() modules {
	binaryModulesOnce.Do(func() {
		info, ok := debug.ReadBuildInfo()
		if !ok {
			return
		}
		binaryModules.main = info.Main.Path
		for _, dep := range info.Deps {
			if dep.Replace != nil {
				binaryModules.deps = append(binaryModules.deps, moduleVersion{dep.Path, dep.Replace.Version})
				continue
			}
			binaryModules.deps = append(binaryModules.deps, moduleVersion{dep.Path, dep.Version})
		}
		// Longest first.
		for i := 1; i < len(binaryModules.deps); i++ {
			for j := i; j > 0 && len(binaryModules.deps[j].path) > len(binaryModules.deps[j-1].path); j-- {
				binaryModules.deps[j], binaryModules.deps[j-1] = binaryModules.deps[j-1], binaryModules.deps[j]
			}
		}
	})
	return binaryModules
}

// stackFrames resolves program counters to frames, without the frames of the
// runtime's panic machinery and of the SDK itself at the top.
func stackFrames(pcs []uintptr) []frame {
	if len(pcs) == 0 {
		return nil
	}

	mods := loadModules()
	resolved := runtime.CallersFrames(pcs)
	var frames []frame

	for {
		f, more := resolved.Next()
		if f.Function != "" || f.File != "" {
			frames = append(frames, newFrame(mods, f.Function, f.File, f.Line))
		}
		if !more || len(frames) >= maxFrames+20 {
			break
		}
	}

	// A panic's stack runs through runtime.gopanic: what is above it is the
	// recovering machinery, what is below it is where the panic happened.
	for index, f := range frames {
		if f.Function == "runtime.gopanic" {
			frames = frames[index+1:]
			// A runtime error passes through helpers of the runtime's own
			// (runtime.panicIndex, runtime.sigpanic) on its way to gopanic.
			for len(frames) > 1 && strings.HasPrefix(frames[0].Function, "runtime.") {
				frames = frames[1:]
			}
			break
		}
	}

	// The SDK's own frames at the top say nothing about the error.
	start := 0
	for start < len(frames) && isSDKFrame(frames[start]) {
		start++
	}
	if start < len(frames) {
		frames = frames[start:]
	}

	if len(frames) > maxFrames {
		frames = frames[:maxFrames]
	}

	return frames
}

const sdkPackage = "github.com/LaraBug/larabug-go"

// isSDKFrame reports whether a frame is the SDK's own, the core's or an
// adapter's, which never leads a report. Their tests are not counted.
func isSDKFrame(f frame) bool {
	return (strings.HasPrefix(f.Function, sdkPackage+".") || strings.HasPrefix(f.Function, sdkPackage+"/")) &&
		!strings.HasSuffix(f.Path, "_test.go")
}

func newFrame(mods modules, function, path string, line int) frame {
	f := frame{Function: function, Path: path, Line: line}
	pkg := packageOf(mods, function)
	f.InApp = isApplication(mods, function, pkg)
	f.File = displayPath(mods, pkg, path, f.InApp)
	return f
}

// isApplication reports whether a function is the application's own code:
// in the main module, or in package main.
func isApplication(mods modules, function, pkg string) bool {
	if pkg == "main" {
		return true
	}
	if mods.main == "" || function == "" {
		return false
	}
	return pkg == mods.main || strings.HasPrefix(pkg, mods.main+"/")
}

// packageOf is a function's package path. The path ends at the first dot
// after the last slash, except that a module path with a dot in its last
// element (gopkg.in/yaml.v3) is known from the build info.
func packageOf(mods modules, function string) string {
	if function == "" {
		return ""
	}

	known := func(module string) (string, bool) {
		if module == "" || !strings.HasPrefix(function, module) {
			return "", false
		}
		rest := function[len(module):]
		switch {
		case strings.HasPrefix(rest, "."):
			return module, true
		case strings.HasPrefix(rest, "/"):
			return module + plainPackage(rest), true
		}
		return "", false
	}

	if pkg, ok := known(mods.main); ok {
		return pkg
	}
	for _, dep := range mods.deps {
		if pkg, ok := known(dep.path); ok {
			return pkg
		}
	}

	return plainPackage(function)
}

// plainPackage cuts a function name at the first dot after its last slash.
func plainPackage(function string) string {
	slash := strings.LastIndexByte(function, '/')
	dot := strings.IndexByte(function[slash+1:], '.')
	if dot < 0 {
		return function
	}
	return function[:slash+1+dot]
}

// moduleRoot is the main module's directory on the machine that built the
// binary, once a frame has shown it.
var moduleRoot struct {
	sync.Mutex
	dir string
}

// displayPath is how a frame's file is shown.
func displayPath(mods modules, pkg, path string, inApp bool) string {
	if path == "" {
		return ""
	}
	slashed := filepath.ToSlash(path)
	base := slashed[strings.LastIndexByte(slashed, '/')+1:]

	if inApp {
		return applicationPath(mods, pkg, slashed, base)
	}

	// A dependency from the module cache, or vendored. A binary built with
	// -trimpath already names it module@version/path.
	if index := strings.LastIndex(slashed, "/pkg/mod/"); index >= 0 {
		return unescapeModulePath(slashed[index+len("/pkg/mod/"):])
	}
	if index := strings.LastIndex(slashed, "/vendor/"); index >= 0 {
		return slashed[index+len("/vendor/"):]
	}

	// The standard library, or a module the binary names without its
	// version: the package's path and the file's name.
	if pkg != "" && !strings.HasPrefix(slashed, pkg+"/") && strings.HasSuffix(filepath.ToSlash(filepath.Dir(path)), "/"+pkg) {
		return pkg + "/" + base
	}

	return slashed
}

// applicationPath shows a file of the main module relative to its root.
func applicationPath(mods modules, pkg, slashed, base string) string {
	// Built with -trimpath: example.com/shop/orders/o.go.
	if mods.main != "" {
		if rest, ok := strings.CutPrefix(slashed, mods.main+"/"); ok {
			return rest
		}
	}

	dir := slashed[:max(strings.LastIndexByte(slashed, '/'), 0)]

	// The package's path inside the module says where the module's root is.
	if pkg != "main" && mods.main != "" {
		relative := strings.TrimPrefix(strings.TrimPrefix(pkg, mods.main), "/")
		root := dir
		if relative != "" {
			root, _ = strings.CutSuffix(dir, "/"+relative)
		}
		if root != dir || relative == "" {
			moduleRoot.Lock()
			moduleRoot.dir = root
			moduleRoot.Unlock()
			if relative == "" {
				return base
			}
			return relative + "/" + base
		}
	}

	moduleRoot.Lock()
	root := moduleRoot.dir
	moduleRoot.Unlock()
	if root == "" {
		root = goModDirectory(dir)
	}
	if root != "" {
		if rest, ok := strings.CutPrefix(slashed, root+"/"); ok {
			return rest
		}
	}

	return slashed
}

// goModDirectory is the nearest directory at or above dir with a go.mod, when
// the source is on this machine. Remembered per directory.
var goModDirectories sync.Map

func goModDirectory(dir string) string {
	if known, ok := goModDirectories.Load(dir); ok {
		return known.(string)
	}

	found := ""
	for current := dir; current != "" && current != "/" && current != "."; current = filepath.ToSlash(filepath.Dir(current)) {
		if _, err := os.Stat(filepath.Join(filepath.FromSlash(current), "go.mod")); err == nil {
			found = current
			break
		}
		if parent := filepath.ToSlash(filepath.Dir(current)); parent == current {
			break
		}
	}

	goModDirectories.Store(dir, found)
	return found
}

// unescapeModulePath undoes the module cache's escaping of capital letters
// (github.com/!lara!bug becomes github.com/LaraBug).
func unescapeModulePath(path string) string {
	if !strings.Contains(path, "!") {
		return path
	}
	var out strings.Builder
	upper := false
	for _, r := range path {
		if r == '!' {
			upper = true
			continue
		}
		if upper && r >= 'a' && r <= 'z' {
			r -= 'a' - 'A'
		}
		upper = false
		out.WriteRune(r)
	}
	return out.String()
}
