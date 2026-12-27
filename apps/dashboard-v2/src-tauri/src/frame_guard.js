// Runs at the start of every frame's document, before the page's own scripts (frame_guard.rs). Tauri gives its API to the
// main frame only, but WebKit puts two things in subframes too, the sandboxed ones included: the app's raw message channel
// (window.webkit.messageHandlers.ipc) and WebRTC, which no Content-Security-Policy stops. A page the model wrote
// (H7.3d, src/lib/artifact-frame.ts) gets neither: if one cannot be taken away, the page does not run.
(function () {
  if (window === window.top) return;
  try {
    if (inWebsite()) return;
    takeAway();
    refuseHints();
  } catch (error) {
    close(error);
  }

  // The frames of a website, in the built-in browser and the other windows that show one, stay as they are. Whatever
  // does not name a website is taken for the app's.
  function inWebsite() {
    var above = window.location && window.location.ancestorOrigins;
    var top = above && above.length ? above[above.length - 1] : "";
    return /^https?:/.test(top) && !/^(https?:\/\/tauri\.localhost|http:\/\/localhost:1420)$/.test(top);
  }

  function takeAway() {
    var bridge = window.webkit;
    if (bridge) {
      // window.webkit itself cannot be removed; its channel is a getter of the prototype.
      remove(Object.getPrototypeOf(bridge), "messageHandlers");
      remove(bridge, "messageHandlers");
      // A getter left anywhere on the chain can still be called on the object.
      for (var owner = bridge; owner; owner = Object.getPrototypeOf(owner)) {
        var left = Object.getOwnPropertyDescriptor(owner, "messageHandlers");
        if (left && (left.get || left.value !== undefined)) throw new Error("messageHandlers is still there");
      }
    }
    ["RTCPeerConnection", "webkitRTCPeerConnection", "WebTransport"].forEach(function (name) {
      remove(window, name);
      if (window[name] !== undefined) throw new Error(name + " is still there");
    });
  }

  // Throws when the property is one that can be neither removed nor defined over.
  function remove(owner, name) {
    delete owner[name];
    Object.defineProperty(owner, name, { value: undefined, writable: false, configurable: false });
  }

  // <link rel="dns-prefetch"> and "preconnect" reach the network whatever the policy says, and do so as the element enters
  // the document, before an observer hears of it. So the usual ways a script makes one are refused, and the observer only
  // clears up after the others. This is no wall: a page that means to get around it can (see artifact-frame.ts).
  function refuseHints() {
    var hint = /(^|\s)(dns-prefetch|preconnect|prefetch|preload|modulepreload|prerender)(\s|$)/i;
    var link = window.HTMLLinkElement.prototype;
    var rel = Object.getOwnPropertyDescriptor(link, "rel");
    var setAttribute = link.setAttribute;
    Object.defineProperty(link, "rel", { configurable: true, enumerable: true, get: rel.get,
      set: function (value) { if (!hint.test(value)) rel.set.call(this, value); } });
    Object.defineProperty(link, "setAttribute", { configurable: true, writable: true,
      value: function (name, value) { if (!/^rel$/i.test(name) || !hint.test(value)) setAttribute.call(this, name, value); } });
    new window.MutationObserver(function () {
      window.document.querySelectorAll("link[rel]").forEach(function (each) { if (hint.test(each.rel)) each.remove(); });
    }).observe(window.document, { childList: true, subtree: true, attributes: true, attributeFilter: ["rel"] });
  }

  // Measured in WebKit: after the policy alone, and after stop() alone, no script of the page runs; emptying the document
  // alone is not enough. Each is tried whatever became of the others.
  function close(error) {
    var document = window.document;
    [
      function () {
        var policy = document.createElement("meta");
        policy.httpEquiv = "Content-Security-Policy";
        policy.content = "default-src 'none'";
        var head = document.createElement("head");
        head.append(policy);
        document.documentElement.prepend(head);
      },
      function () { window.stop(); },
      function () { document.replaceChildren(); },
      function () { console.error("frame_guard: the page was not opened", error); },
    ].forEach(function (step) { try { step(); } catch (_) { /* the next one */ } });
  }
})();
