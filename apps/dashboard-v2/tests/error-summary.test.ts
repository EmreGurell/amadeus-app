import { ApiError } from "@/lib/api";
import { describeError, redactSensitive } from "@/lib/error-summary";
import { ACKED_TURN_LIMIT, chatTurnOwnedHere, rememberAckedTurn } from "@/lib/chat-turn-manager";

vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn(), Channel: class {} }));

describe("describeError", () => {
  it("keeps only the status and the body's short message of an API error", () => {
    const error = new ApiError(400, JSON.stringify({ message: "Kayıt reddedildi", token: "sk-secret", path: "/Users/x/y" }));
    expect(describeError(error)).toBe("HTTP 400: Kayıt reddedildi");
  });

  it("uses the gateway's error field, flattens it to one line and bounds its length", () => {
    const summary = describeError(new ApiError(409, JSON.stringify({ error: `turn\nbusy ${"x".repeat(400)}` })));
    expect(summary.startsWith("HTTP 409: turn busy x")).toBe(true);
    expect(summary).not.toContain("\n");
    expect(summary.length).toBeLessThanOrEqual("HTTP 409: ".length + 200);
  });

  it("joins a validation message list", () => {
    expect(describeError(new ApiError(400, JSON.stringify({ message: ["a must be set", "b too long"] }))))
      .toBe("HTTP 400: a must be set; b too long");
  });

  it("shows only the status for a body that is not JSON or has no short reason", () => {
    const html = `<html>${"secret /Users/x/y ".repeat(50)}</html>`;
    expect(describeError(new ApiError(502, html))).toBe("HTTP 502");
    expect(describeError(new ApiError(500, JSON.stringify({ token: "sk-secret" })))).toBe("HTTP 500");
  });

  it("does not repeat a transport failure's native text", () => {
    expect(describeError(new ApiError(0, "error sending request for url (http://127.0.0.1:3100/x?token=sk-secret)")))
      .toBe("İstek tamamlanamadı");
  });

  it("shows the app's own fixed messages as they are", () => {
    const message = "Sohbet öğesi başka bir istemcide değişti; sunucudaki sürüm korundu ve yerel düzenleme kaydedilmedi.";
    expect(describeError(new Error(message))).toBe(message);
  });

  it("names other errors only by their type, since their text can quote a response", () => {
    let parseError: unknown;
    try { JSON.parse("<html>sk-secret</html>"); } catch (error) { parseError = error; }
    expect(describeError(parseError)).toBe("SyntaxError");
    expect(describeError({ body: "sk-secret" })).toBe("Bilinmeyen hata");
  });

  it("summarizes the native stream's HTTP failure text like an API error", () => {
    const body = JSON.stringify({ message: "Akış reddedildi", token: "sk-secret", path: "/Users/x/y" });
    expect(describeError(`HTTP 500: ${body}`)).toBe("HTTP 500: Akış reddedildi");
    expect(describeError(new Error(`HTTP 503: ${body}`))).toBe("HTTP 503: Akış reddedildi");
    expect(describeError("HTTP 502: <html>sk-secret</html>")).toBe("HTTP 502");
  });

  it("keeps the native layer's fixed connection prefix but not the URL or raw error after it", () => {
    const url = "http://127.0.0.1:8080/v1/chat/stream?token=abc";
    for (const [text, expected] of [
      [`Gateway'e ulaşılamadı: error sending request for url (${url})`, "Amadeus servisine ulaşılamadı"],
      [`gateway'e ulaşılamadı: error sending request for url (${url})`, "Amadeus servisine ulaşılamadı"],
      [`backend'e ulaşılamadı: error sending request for url (${url})`, "Amadeus servisine ulaşılamadı"],
    ]) {
      const summary = describeError(text);
      expect(summary).toBe(expected);
      expect(summary).not.toContain("127.0.0.1");
      expect(summary).not.toContain("token");
    }
  });

  it("keeps the native timeout text as it is", () => {
    expect(describeError("İstek zaman aşımına uğradı")).toBe("İstek zaman aşımına uğradı");
  });

  it("applies the same prefix rule to a status 0 API error", () => {
    const summary = describeError(new ApiError(0, "gateway'e ulaşılamadı: error sending request for url (http://127.0.0.1:8080/x?token=abc)"));
    expect(summary).toBe("Amadeus servisine ulaşılamadı");
    expect(summary).not.toContain("token");
    expect(describeError(new ApiError(0, "İstek zaman aşımına uğradı"))).toBe("İstek zaman aşımına uğradı");
  });

  it("does not repeat an unknown native failure text", () => {
    expect(describeError("Akış okunamadı: error decoding response body from http://127.0.0.1:8080/v1?token=sk-secret"))
      .toBe("İstek tamamlanamadı");
    // A known prefix glued to other text without the colon is not the native message.
    expect(describeError("Gateway'e ulaşılamadıx http://127.0.0.1:8080/?token=sk-secret")).toBe("İstek tamamlanamadı");
  });
});

describe("secrets inside the shown reason", () => {
  const leaky = "open /Users/x/secret/app.db: permission denied token=sk-live-abc123def456ghi789jkl012";

  it.each([
    ["the gateway's error field", () => new ApiError(500, JSON.stringify({ error: leaky }))],
    ["the backend's message field", () => new ApiError(500, JSON.stringify({ message: leaky }))],
    ["a validation message list", () => new ApiError(500, JSON.stringify({ message: ["ok", leaky] }))],
    ["the native stream's HTTP text", () => `HTTP 500: ${JSON.stringify({ error: leaky })}`],
    ["a wrapped native HTTP text", () => new Error(`HTTP 500: ${JSON.stringify({ error: leaky })}`)],
  ])("masks paths and secrets in %s but keeps the status and the harmless reason", (_name, make) => {
    const summary = describeError(make());
    expect(summary).toContain("HTTP 500");
    expect(summary).toContain("permission denied");
    expect(summary).toContain("<yol>");
    expect(summary).toContain("<gizli>");
    for (const leak of ["/Users", "app.db", "sk-live", "abc123"]) expect(summary).not.toContain(leak);
  });

  it("masks a plain Error's text before showing it", () => {
    expect(describeError(new Error(leaky))).toBe("open <yol>: permission denied token=<gizli>");
  });

  it("masks before cutting, so a long reason never keeps half a secret", () => {
    const summary = describeError(new ApiError(500, JSON.stringify({ error: `${"x ".repeat(90)}token=sk-${"a1".repeat(40)}` })));
    expect(summary).not.toMatch(/sk-a1/);
  });
});

describe("redactSensitive", () => {
  it.each([
    ["/Users/x/y/app.db", "<yol>"],
    ["open /home/x/.ssh/id_ed25519: denied", "open <yol>: denied"],
    ["/private/var/folders/ab/T/x.sock", "<yol>"],
    ["/var/lib/amadeus/db", "<yol>"],
    ["mkdir /tmp/amadeus-123: exists", "mkdir <yol>: exists"],
    // An unquoted path runs past spaces and quotes to ": ", the line end or the text end.
    ["read ~/.amadeus/config.yaml: failed", "read <yol>: failed"],
    ["C:\\Users\\x\\AppData\\db.sqlite: locked", "<yol>: locked"],
    ["load \"/Users/x/a b\"", "load \"<yol>\""],
    ["file:///Users/x/y.txt", "<yol>"],
  ])("masks the absolute path in %j", (input, expected) => {
    expect(redactSensitive(input)).toBe(expected);
  });

  it.each([
    ["open /Users/x/a b/c.db: permission denied", "open <yol>: permission denied", ["/Users", "a b", "c.db"]],
    ["cannot read \"/Users/x/My Files/k.txt\" now", "cannot read \"<yol>\" now", ["/Users", "My", "Files", "k.txt"]],
    ["cannot read '/Users/x/My Files/k.txt' now", "cannot read '<yol>' now", ["/Users", "My", "Files", "k.txt"]],
    ["cannot read `/Users/x/My Files/k.txt` now", "cannot read `<yol>` now", ["/Users", "My", "Files", "k.txt"]],
    ["failed at /tmp/a b", "failed at <yol>", ["/tmp", "a b", "> b", "b"]],
    ["read ~/My Docs/k.txt\nnext line", "read <yol>\nnext line", ["~/", "My", "Docs", "k.txt"]],
    ["copy C:\\My Files\\k.txt: denied", "copy <yol>: denied", ["C:", "My", "Files", "k.txt"]],
    ["open file:///Users/x/My Files/k.txt: gone", "open <yol>: gone", ["file:", "/Users", "My", "Files", "k.txt"]],
    // A quote inside an unquoted path does not end it.
    ["open /Users/x/My' Files/k.txt: denied", "open <yol>: denied", ["/Users", "My", "Files", "k.txt", "'"]],
    ["stat /tmp/a\"b c: missing", "stat <yol>: missing", ["/tmp", "a\"b", "b c", "\""]],
    // A quoted path whose closing quote never comes runs to ": ", the line end or the text end.
    ["load \"/Users/x/My Files/k.txt: denied", "load \"<yol>: denied", ["/Users", "My", "Files", "k.txt"]],
    ["load '/Users/x/My Files/k.txt\nnext line", "load '<yol>\nnext line", ["/Users", "My", "Files", "k.txt"]],
    ["load `/Users/x/My Files/k.txt", "load `<yol>", ["/Users", "My", "Files", "k.txt"]],
  ])("masks the whole path with its spaces in %j", (input, expected, leaks) => {
    const out = redactSensitive(input);
    expect(out).toBe(expected);
    for (const leak of leaks) expect(out).not.toContain(leak);
  });

  it("leaves no part of either path when one text names two", () => {
    const out = redactSensitive("rename /Users/x/a b to /Users/x/c d: exists");
    expect(out.startsWith("rename <yol>")).toBe(true);
    expect(out.endsWith(": exists")).toBe(true);
    for (const leak of ["/Users", "x/", "a b", "c d", " b ", " d"]) expect(out).not.toContain(leak);
  });

  it("does not leave the tail of a spaced path in a shown error", () => {
    const summary = describeError(new Error("open /Users/x/a b/c.db: permission denied"));
    expect(summary).toBe("open <yol>: permission denied");
  });

  it("keeps a URL's scheme, host and path but drops its credentials, query and fragment", () => {
    expect(redactSensitive("GET https://user:pa55@api.example.com/v1/x?token=abc&q=1#frag failed"))
      .toBe("GET https://api.example.com/v1/x failed");
    expect(redactSensitive("dial http://127.0.0.1:8080/v1/chat/stream?key=s3cr3t: refused"))
      .toBe("dial http://127.0.0.1:8080/v1/chat/stream: refused");
  });

  it.each([
    ["sk-ant-api03-abcdefgh12345678", "<gizli>"],
    ["pk_live_abcdefgh12345678", "<gizli>"],
    ["ghp_abcdefghijklmnop1234", "<gizli>"],
    ["xoxb-1234-5678-abcdef", "<gizli>"],
  ])("masks the known secret prefix in %j", (input, expected) => {
    expect(redactSensitive(`bad credential ${input} rejected`)).toBe(`bad credential ${expected} rejected`);
  });

  it("masks a Bearer value and an authorization header", () => {
    expect(redactSensitive("sent Bearer abc.def-ghi")).toBe("sent Bearer <gizli>");
    expect(redactSensitive("Authorization: Bearer abc.def-ghi")).toBe("Authorization: <gizli>");
    expect(redactSensitive("authorization=Basic dXNlcjpwYXNz")).toBe("authorization=<gizli>");
  });

  it.each([
    ["token=abc", "token=<gizli>"],
    ["api_key: abc", "api_key: <gizli>"],
    ["secret=\"a b c\"", "secret=<gizli>"],
    ["password='hunter2'", "password=<gizli>"],
    ["access-token=abc, retry", "access-token=<gizli>, retry"],
  ])("masks the named secret value in %j", (input, expected) => {
    expect(redactSensitive(input)).toBe(expected);
  });

  it("masks long hex and base64 runs but not a UUID or a long identifier", () => {
    expect(redactSensitive("sha 0123456789abcdef0123456789abcdef mismatch")).toBe("sha <gizli> mismatch");
    expect(redactSensitive("blob QUJDREVGR0hJSktMTU5PUFFSU1RVVldY== bad")).toBe("blob <gizli> bad");
    expect(redactSensitive("turn 123e4567-e89b-12d3-a456-426614174000 not found"))
      .toBe("turn 123e4567-e89b-12d3-a456-426614174000 not found");
    expect(redactSensitive("chat_session_reservation_failed")).toBe("chat_session_reservation_failed");
  });

  it("masks a JWT", () => {
    expect(redactSensitive("expired eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJl"))
      .toBe("expired <gizli>");
    expect(redactSensitive("bad abcdefghij1.klmnopqrst2.uvwxyzabcd3 token")).toBe("bad <gizli> token");
  });

  it("masks an email address", () => {
    expect(redactSensitive("no account for someone.else+x@example.co.uk")).toBe("no account for <gizli>");
  });

  it.each([
    "Sohbet öğesi başka bir istemcide değişti; sunucudaki sürüm korundu ve yerel düzenleme kaydedilmedi.",
    "İstek zaman aşımına uğradı",
    "Gateway'e ulaşılamadı",
    "Kayıt reddedildi",
    "turn busy",
  ])("leaves the fixed text %j unchanged", (text) => {
    expect(redactSensitive(text)).toBe(text);
    expect(describeError(new Error(text))).toBe(text);
  });
});

describe("acked turn memory", () => {
  it("keeps the newest acked turns and forgets the oldest past its limit", () => {
    const prefix = `acked-limit-${Date.now()}`;
    for (let index = 0; index <= ACKED_TURN_LIMIT; index += 1) rememberAckedTurn(`${prefix}-${index}`);
    expect(chatTurnOwnedHere(`${prefix}-0`)).toBe(false);
    expect(chatTurnOwnedHere(`${prefix}-1`)).toBe(true);
    expect(chatTurnOwnedHere(`${prefix}-${ACKED_TURN_LIMIT}`)).toBe(true);
  });
});
