// Loads a built render-cost page in its own WKWebView (the engine the desktop app uses) and reports the CPU time of
// that view's own WebContent and GPU processes. It never looks at any other process.
//   measure <dist folder> <hash> [seconds] [file to write a `sample` of the WebContent process to]
import AppKit
import Darwin
import WebKit

final class Files: NSObject, WKURLSchemeHandler {
  let root: URL
  init(root: URL) { self.root = root }
  func webView(_ webView: WKWebView, start task: WKURLSchemeTask) {
    let url = task.request.url!
    let file = root.appendingPathComponent(url.path)
    let types = ["html": "text/html", "js": "text/javascript", "css": "text/css", "svg": "image/svg+xml", "woff2": "font/woff2", "png": "image/png"]
    guard let data = try? Data(contentsOf: file) else { task.didFailWithError(URLError(.fileDoesNotExist)); return }
    let headers = ["Content-Type": types[file.pathExtension] ?? "application/octet-stream", "Access-Control-Allow-Origin": "*"]
    task.didReceive(HTTPURLResponse(url: url, statusCode: 200, httpVersion: "HTTP/1.1", headerFields: headers)!)
    task.didReceive(data)
    task.didFinish()
  }
  func webView(_ webView: WKWebView, stop task: WKURLSchemeTask) {}
}

func cpuSeconds(_ pid: pid_t) -> Double {
  var info = rusage_info_v4()
  let status = withUnsafeMutablePointer(to: &info) {
    $0.withMemoryRebound(to: rusage_info_t?.self, capacity: 1) { proc_pid_rusage(pid, RUSAGE_INFO_V4, $0) }
  }
  guard status == 0 else { return .nan }
  var base = mach_timebase_info_data_t()
  mach_timebase_info(&base)
  return Double(info.ri_user_time + info.ri_system_time) * Double(base.numer) / Double(base.denom) / 1e9
}

let arguments = CommandLine.arguments
let seconds = arguments.count > 3 ? Double(arguments[3])! : 8
let samplePath = arguments.count > 4 ? arguments[4] : nil

let application = NSApplication.shared
application.setActivationPolicy(.accessory)
let configuration = WKWebViewConfiguration()
configuration.setURLSchemeHandler(Files(root: URL(fileURLWithPath: arguments[1])), forURLScheme: "bench")
let view = WKWebView(frame: NSRect(x: 0, y: 0, width: 1400, height: 900), configuration: configuration)
// The window is off every screen; without this WebKit would stop rendering it.
let occlusion = NSSelectorFromString("_setWindowOcclusionDetectionEnabled:")
if view.responds(to: occlusion) {
  typealias Setter = @convention(c) (AnyObject, Selector, Bool) -> Void
  unsafeBitCast(view.method(for: occlusion), to: Setter.self)(view, occlusion, false)
}
// Nothing of this tool may show up on the person's screen. AppKit may pull a window back onto a screen, so that is
// switched off, and the frame is checked against every screen before and after the window is ordered in.
final class OffscreenWindow: NSWindow {
  override func constrainFrameRect(_ frameRect: NSRect, to screen: NSScreen?) -> NSRect { frameRect }
  override var canBecomeKey: Bool { false }
  override var canBecomeMain: Bool { false }
}
let screens = NSScreen.screens.reduce(NSRect.zero) { $0.union($1.frame) }
let window = OffscreenWindow(contentRect: view.frame, styleMask: [.borderless], backing: .buffered, defer: false)
window.contentView = view
window.ignoresMouseEvents = true
window.hasShadow = false
window.collectionBehavior = [.stationary, .ignoresCycle, .transient]
func requireOffscreen() {
  if NSScreen.screens.contains(where: { $0.frame.intersects(window.frame) }) {
    window.orderOut(nil)
    print("the window would be visible at \(window.frame); not measuring")
    exit(2)
  }
}
window.setFrameOrigin(NSPoint(x: screens.maxX + 4000, y: screens.maxY + 4000))
requireOffscreen()
window.orderBack(nil)
requireOffscreen()
Timer.scheduledTimer(withTimeInterval: 0.2, repeats: true) { _ in requireOffscreen() }
FileHandle.standardError.write("window \(window.frame), screens \(screens)\n".data(using: .utf8)!)
view.load(URLRequest(url: URL(string: "bench://page/tests/render-cost/index.html#\(arguments[2])")!))

func pid(_ key: String) -> pid_t { (view.value(forKey: key) as? NSNumber)?.int32Value ?? 0 }
func after(_ delay: Double, _ body: @escaping () -> Void) { DispatchQueue.main.asyncAfter(deadline: .now() + delay, execute: body) }

func whenDrawn(_ body: @escaping () -> Void) {
  view.evaluateJavaScript("typeof report === 'function' && !!document.querySelector('[data-rail-turn]')") { value, _ in
    if value as? Bool == true { body() } else { after(0.5) { whenDrawn(body) } }
  }
}

whenDrawn {
  // Entrances and the first layout settle before the clock starts.
  after(Double(ProcessInfo.processInfo.environment["SETTLE"] ?? "") ?? 25) {
    let web = pid("_webProcessIdentifier"), gpu = pid("_gpuProcessIdentifier")
    let start = Date(), webStart = cpuSeconds(web), gpuStart = cpuSeconds(gpu)
    if let samplePath {
      let sampler = Process()
      sampler.executableURL = URL(fileURLWithPath: "/usr/bin/sample")
      sampler.arguments = ["\(web)", "4", "-file", samplePath]
      sampler.standardOutput = FileHandle.standardError
      try? sampler.run()
    }
    after(seconds) {
      let elapsed = Date().timeIntervalSince(start)
      let webShare = (cpuSeconds(web) - webStart) / elapsed * 100, gpuShare = (cpuSeconds(gpu) - gpuStart) / elapsed * 100
      if let probe = ProcessInfo.processInfo.environment["PROBE"], let script = try? String(contentsOfFile: probe, encoding: .utf8) {
        view.callAsyncJavaScript(script, arguments: [:], in: nil, in: .page) { print((try? $0.get()) as? String ?? "\($0)"); exit(0) }
        return
      }
      // Frames are counted after the CPU window, since asking for them makes the page render.
      view.callAsyncJavaScript("""
        const scroller = [...document.querySelectorAll('[role=log] *')].find((element) => element.scrollHeight > element.clientHeight + 50 && /auto|scroll/.test(getComputedStyle(element).overflowY));
        const scroll = []; for (let round = 0; round < 5; round += 1) { scroll.push([scroller?.scrollTop, scroller?.scrollHeight, scroller?.clientHeight]); await new Promise((resolve) => setTimeout(resolve, 100)); }
        const times = []; await new Promise((resolve) => { const tick = (now) => { times.push(now); times.length > 120 || now - times[0] > 4000 ? resolve() : requestAnimationFrame(tick); }; requestAnimationFrame(tick); });
        return JSON.stringify({ fps: Math.round((times.length - 1) / (times.at(-1) - times[0]) * 1000), visible: document.visibilityState, scroll }) + ' ' + report();
        """, arguments: [:], in: nil, in: .page) { result in
        let page = (try? result.get()) as? String ?? "\(result)"
        print(String(format: "%@ | WebContent %.1f%% | GPU %.1f%% | %@", arguments[2], webShare, gpuShare, page))
        exit(0)
      }
    }
  }
}
after(180) { print("timeout"); exit(1) }
application.run()
