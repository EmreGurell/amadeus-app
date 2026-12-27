// The app of live_darwin_test.go. Its window is see-through and takes no click; macOS
// tells nothing of the inside of a window that is off the screen.
import AppKit
// A surface drawn by hand: accessibility tells nothing of what is in it.
class Canvas: NSView {
  var hit: ((NSPoint) -> Void)?
  override var isFlipped: Bool { true }
  override func isAccessibilityElement() -> Bool { false }
  override func draw(_ r: NSRect) { NSColor.red.setFill(); bounds.fill() }
  override func mouseDown(with e: NSEvent) { hit?(convert(e.locationInWindow, from: nil)) }
}
class D: NSObject, NSApplicationDelegate {
  var w: NSWindow!; var n = 0
  let label = NSTextField(labelWithString: "CU-LABEL-41"), field = NSTextField(string: "ilk"), gone = NSButton(title: "Sil", target: nil, action: nil)
  func applicationDidFinishLaunching(_ a: Notification) {
    let bar = NSMenu(), first = NSMenuItem(), file = NSMenuItem(), fileMenu = NSMenu(title: "Dosya")
    first.submenu = NSMenu(title: "CUProbe"); bar.addItem(first)
    let new = NSMenuItem(title: "Yeni Kayıt", action: #selector(made), keyEquivalent: ""); new.target = self
    let small = NSMenuItem(title: "Kenara Al", action: #selector(aside), keyEquivalent: ""); small.target = self
    fileMenu.addItem(new); fileMenu.addItem(small); file.title = "Dosya"; file.submenu = fileMenu; bar.addItem(file); NSApp.mainMenu = bar
    w = NSWindow(contentRect: NSRect(x: 300, y: 300, width: 420, height: 260), styleMask: [.titled], backing: .buffered, defer: false)
    w.title = "CU Probe"; w.alphaValue = 0; w.ignoresMouseEvents = true
    w.collectionBehavior = [.canJoinAllApplications] // Stage Manager leaves it its size
    let say = NSButton(title: "Say", target: self, action: #selector(hit)), secret = NSSecureTextField(string: "SECRET-99")
    gone.target = self; gone.action = #selector(hit)
    for (v, y) in [(label, 200), (field, 160), (secret, 120), (say, 60), (gone, 20)] as [(NSView, CGFloat)] { v.frame = NSRect(x: 20, y: y, width: 300, height: 28); w.contentView!.addSubview(v) }
    let canvas = Canvas(frame: NSRect(x: 330, y: 20, width: 80, height: 200))
    canvas.hit = { [unowned self] p in n += 1; label.stringValue = "NOKTA-\(n)-\(Int(p.x.rounded()))-\(Int(p.y.rounded()))" }
    w.contentView!.addSubview(canvas)
    w.orderBack(nil)
  }
  @objc func hit() { n += 1; label.stringValue = "BASILDI-\(n)" }
  @objc func made() { n += 1; label.stringValue = "MENU-\(n)" }
  @objc func aside() { w.collectionBehavior = [] }
}
let app = NSApplication.shared; let d = D(); app.delegate = d; app.setActivationPolicy(.regular); app.run()
