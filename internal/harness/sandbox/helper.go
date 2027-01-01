package sandbox

// HelperCommand is the argument that turns an Amadeus program into the Linux
// cage's launcher (cage_linux.go): it locks itself in and becomes the command.
const HelperCommand = "sandbox-exec"

// helperReady: this program's main answers HelperCommand. A program that does
// not (a test binary) would start itself over and over instead.
var helperReady bool

// RunHelper is called first thing in main. On Linux it does not return when the
// program was started as the launcher.
func RunHelper(args []string) {
	helperReady = true
	if len(args) > 1 && args[1] == HelperCommand {
		helperMain(args[2:])
	}
}
