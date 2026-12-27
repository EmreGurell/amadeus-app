import AppKit
import AVFAudio
import AVFoundation
import Speech

func requestSpeechRecognitionAuthorization() async -> SFSpeechRecognizerAuthorizationStatus {
  await withCheckedContinuation { continuation in
    SFSpeechRecognizer.requestAuthorization { continuation.resume(returning: $0) }
  }
}

final class ListenWindow: NSObject, NSApplicationDelegate {
  static let shared = ListenWindow()

  private var window: NSWindow?
  private var transcript: NSTextField?
  private var button: NSButton?
  private var engine: AVAudioEngine?
  private var analyzer: SpeechAnalyzer?
  private var inputContinuation: AsyncStream<AnalyzerInput>.Continuation?
  private var resultsTask: Task<Void, Never>?
  private var listening = false

  func open() {
    let launch = {
      let app = NSApplication.shared
      app.setActivationPolicy(.regular)
      app.delegate = self
      app.run()
    }
    if Thread.isMainThread {
      launch()
    } else {
      DispatchQueue.main.sync(execute: launch)
    }
  }

  func applicationDidFinishLaunching(_ notification: Notification) {
    let window = NSWindow(
      contentRect: NSRect(x: 0, y: 0, width: 560, height: 220),
      styleMask: [.titled, .closable],
      backing: .buffered,
      defer: false
    )
    window.title = "Ses denemesi"
    let prompt = NSTextField(wrappingLabelWithString: "Şunu söyle: Bu branch'te failover için regression test yaz.")
    prompt.frame = NSRect(x: 20, y: 150, width: 520, height: 40)
    let transcript = NSTextField(wrappingLabelWithString: "Dinle'ye bas. İzin sorarsa mikrofonu aç.")
    transcript.frame = NSRect(x: 20, y: 70, width: 520, height: 70)
    let button = NSButton(title: "Dinle", target: self, action: #selector(toggle))
    button.frame = NSRect(x: 20, y: 20, width: 120, height: 32)
    window.contentView?.addSubview(prompt)
    window.contentView?.addSubview(transcript)
    window.contentView?.addSubview(button)
    window.center()
    window.makeKeyAndOrderFront(nil)
    self.window = window
    self.transcript = transcript
    self.button = button
    NSApp.activate(ignoringOtherApps: true)
  }

  @objc private func toggle() {
    listening ? stop() : start()
  }

  private func start() {
    listening = true
    button?.title = "Bitir"
    transcript?.stringValue = "Dinliyorum…"
    Task { @MainActor in
      let status = await requestSpeechRecognitionAuthorization()
      guard status == .authorized else {
        fail("Konuşma tanıma izni yok.")
        return
      }
      await capture()
    }
  }

  @MainActor
  private func capture() async {
    let locale = await DictationTranscriber.supportedLocale(equivalentTo: Locale(identifier: "tr-TR"))
      ?? Locale(identifier: "tr-TR")
    let module = DictationTranscriber(locale: locale, preset: .progressiveShortDictation)
    let context = AnalysisContext()
    context.contextualStrings[.general] = ["branch", "failover", "regression"]
    let analyzer = SpeechAnalyzer(modules: [module])
    do {
      try await analyzer.setContext(context)
      let engine = AVAudioEngine()
      let input = engine.inputNode
      let hardware = input.inputFormat(forBus: 0)
      guard hardware.sampleRate > 0 else {
        fail("Mikrofon formatı okunamadı.")
        return
      }
      guard let speechFormat = await SpeechAnalyzer.bestAvailableAudioFormat(
        compatibleWith: [module],
        considering: hardware
      ) else {
        fail("Tanıyıcının ses formatı yok.")
        return
      }
      guard let converter = AVAudioConverter(from: hardware, to: speechFormat) else {
        fail("Ses dönüştürücü kurulamadı.")
        return
      }
      try await analyzer.prepareToAnalyze(in: speechFormat)
      let (stream, continuation) = AsyncStream<AnalyzerInput>.makeStream()
      inputContinuation = continuation
      self.engine = engine
      let deliver = DispatchQueue(label: "amadeus.voice.buffers")
      input.installTap(onBus: 0, bufferSize: 4096, format: hardware) { buffer, _ in
        guard let copy = copyBuffer(buffer) else { return }
        deliver.async {
          guard let converted = convert(copy, with: converter, to: speechFormat) else { return }
          continuation.yield(AnalyzerInput(buffer: converted))
        }
      }
      engine.prepare()
      try engine.start()
      self.analyzer = analyzer
      resultsTask = Task { await collect(module) }
      Task { @MainActor in
        do {
          try await analyzer.start(inputSequence: stream)
        } catch {
          self.handleAnalyzerStartFailure(error)
        }
      }
    } catch {
      fail(error.localizedDescription)
    }
  }

  private func handleAnalyzerStartFailure(_ error: Error) {
    guard listening else { return }
    engine?.inputNode.removeTap(onBus: 0)
    engine?.stop()
    engine = nil
    inputContinuation?.finish()
    inputContinuation = nil
    analyzer = nil
    resultsTask?.cancel()
    resultsTask = nil
    fail(error.localizedDescription)
  }

  private func collect(_ module: DictationTranscriber) async {
    do {
      for try await result in module.results {
        let text = String(result.text.characters)
        let shown = result.isFinal ? text : "\(text) …"
        await MainActor.run { self.transcript?.stringValue = shown }
      }
    } catch {
      if !Task.isCancelled {
        await MainActor.run { self.fail(error.localizedDescription) }
      }
    }
  }

  private func stop() {
    listening = false
    button?.title = "Dinle"
    engine?.inputNode.removeTap(onBus: 0)
    engine?.stop()
    engine = nil
    inputContinuation?.finish()
    inputContinuation = nil
    let analyzer = self.analyzer
    self.analyzer = nil
    Task {
      do {
        try await analyzer?.finalizeAndFinishThroughEndOfInput()
        await resultsTask?.value
      } catch {
        await MainActor.run { self.fail(error.localizedDescription) }
      }
    }
  }

  private func fail(_ message: String) {
    listening = false
    button?.title = "Dinle"
    transcript?.stringValue = message
    engine?.stop()
  }
}

@MainActor
final class RecordSession {
  private let path: String
  private let writeQueue = DispatchQueue(label: "amadeus.voice.recording")
  private let writeFailure = RecordWriteFailure()
  private var engine: AVAudioEngine?
  private var writer: PCMRecorder?
  private var finishContinuation: CheckedContinuation<Void, Never>?
  private var finished = false

  init(path: String) {
    self.path = path
  }

  func run() async {
    guard await microphoneIsAuthorized() else {
      emit(["error": "Mikrofon izni verilmedi. Amadeus ayarlarından mikrofon erişimine izin verin.", "incomplete": true])
      return
    }

    do {
      try startRecording()
      await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
        finishContinuation = continuation
        watchStop()
      }
    } catch {
      engine?.stop()
      engine = nil
      writer = nil
      emit(["error": "Ses kaydı başlatılamadı: \(error.localizedDescription)", "incomplete": true])
    }
  }

  private func startRecording() throws {
    let outputURL = URL(fileURLWithPath: path)
    try FileManager.default.createDirectory(
      at: outputURL.deletingLastPathComponent(),
      withIntermediateDirectories: true
    )
    let engine = AVAudioEngine()
    let input = engine.inputNode
    let hardwareFormat = input.inputFormat(forBus: 0)
    guard hardwareFormat.sampleRate > 0 else {
      throw RecordingError("Mikrofon formatı okunamadı.")
    }
    guard let outputFormat = AVAudioFormat(
      commonFormat: .pcmFormatInt16,
      sampleRate: 16_000,
      channels: 1,
      interleaved: true
    ) else {
      throw RecordingError("WAV ses formatı kurulamadı.")
    }
    guard let converter = AVAudioConverter(from: hardwareFormat, to: outputFormat) else {
      throw RecordingError("Ses dönüştürücü kurulamadı.")
    }
    let audioFile = try AVAudioFile(
      forWriting: outputURL,
      settings: outputFormat.settings,
      commonFormat: .pcmFormatInt16,
      interleaved: true
    )
    let recorder = PCMRecorder(audioFile)
    self.engine = engine
    self.writer = recorder
    let levelThrottle = LevelEmissionThrottle()
    let writeFailure = self.writeFailure
    let writeQueue = self.writeQueue
    input.installTap(onBus: 0, bufferSize: 8192, format: hardwareFormat) { buffer, _ in
      if levelThrottle.shouldEmit() {
        emit(["level": normalizedMicrophoneLevel(buffer)])
      }
      guard let copy = copyBuffer(buffer) else { return }
      writeQueue.async {
        guard writeFailure.value == nil else { return }
        guard let converted = convert(copy, with: converter, to: outputFormat) else {
          writeFailure.record("Ses WAV biçimine dönüştürülemedi.")
          return
        }
        do {
          try recorder.write(converted)
        } catch {
          writeFailure.record(error.localizedDescription)
        }
      }
    }
    engine.prepare()
    try engine.start()
  }

  private func watchStop() {
    Thread {
      while let line = readLine(strippingNewline: true) {
        if line == "stop" { break }
      }
      Task { @MainActor in await self.stop() }
    }.start()
  }

  private func stop() async {
    guard !finished else { return }
    finished = true
    engine?.inputNode.removeTap(onBus: 0)
    engine?.stop()
    engine = nil
    writeQueue.sync {}
    let hasWriter = writer != nil
    writer = nil
    if let failure = writeFailure.value {
      emit(["error": "Ses kaydı yazılamadı: \(failure)", "incomplete": true])
    } else if hasWriter {
      emit(["recorded": path])
    } else {
      emit(["error": "Ses kaydı açılamadı.", "incomplete": true])
    }
    finishContinuation?.resume()
    finishContinuation = nil
  }

  private func microphoneIsAuthorized() async -> Bool {
    switch AVCaptureDevice.authorizationStatus(for: .audio) {
    case .authorized:
      return true
    case .notDetermined:
      return await withCheckedContinuation { continuation in
        AVCaptureDevice.requestAccess(for: .audio) { continuation.resume(returning: $0) }
      }
    case .denied, .restricted:
      return false
    @unknown default:
      return false
    }
  }
}

private struct RecordingError: LocalizedError {
  let message: String

  init(_ message: String) {
    self.message = message
  }

  var errorDescription: String? { message }
}

private final class PCMRecorder: @unchecked Sendable {
  private let audioFile: AVAudioFile

  init(_ audioFile: AVAudioFile) {
    self.audioFile = audioFile
  }

  func write(_ buffer: AVAudioPCMBuffer) throws {
    try audioFile.write(from: buffer)
  }
}

private final class RecordWriteFailure: @unchecked Sendable {
  private let lock = NSLock()
  private var message: String?

  var value: String? {
    lock.lock()
    defer { lock.unlock() }
    return message
  }

  func record(_ value: String) {
    lock.lock()
    defer { lock.unlock() }
    if message == nil { message = value }
  }
}

func convert(
  _ buffer: AVAudioPCMBuffer,
  with converter: AVAudioConverter,
  to format: AVAudioFormat
) -> AVAudioPCMBuffer? {
  let ratio = format.sampleRate / buffer.format.sampleRate
  let capacity = AVAudioFrameCount(Double(buffer.frameLength) * ratio) + 32
  guard let output = AVAudioPCMBuffer(pcmFormat: format, frameCapacity: capacity) else { return nil }
  var error: NSError?
  var supplied = false
  converter.convert(to: output, error: &error) { _, status in
    if supplied {
      status.pointee = .noDataNow
      return nil
    }
    supplied = true
    status.pointee = .haveData
    return buffer
  }
  if error != nil || output.frameLength == 0 { return nil }
  return output
}

@MainActor
final class DictateSession {
  private static let assetInstallationWaitTimeout: Duration = .seconds(60)
  private static let assetStatusPollInterval: Duration = .milliseconds(250)
  private static let assetInstallationRequestAttempts = 2

  private let localeIdentifier: String
  private var setupTask: Task<Void, Never>?
  private var activeAssetInstallationRequest: AssetInstallationRequest?
  private var engine: AVAudioEngine?
  private var analyzer: SpeechAnalyzer?
  private var inputContinuation: AsyncStream<AnalyzerInput>.Continuation?
  private var resultsTask: Task<Void, Never>?
  private var finishContinuation: CheckedContinuation<Void, Never>?
  private var finished = false
  private var stopRequested = false
  private var stopFailed = false
  private var resultsFailed = false

  init(localeIdentifier: String = "tr-TR") {
    self.localeIdentifier = localeIdentifier
  }

  func run() async {
    await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
      finishContinuation = continuation
      setupTask = Task { await self.begin() }
    }
  }

  private func begin() async {
    guard await microphoneIsAuthorized() else {
      emit(["error": "Mikrofon izni verilmedi. Amadeus ayarlarından mikrofon erişimine izin verin."])
      finish()
      return
    }
    guard await requestSpeechRecognitionAuthorization() == .authorized else {
      emit(["error": "Konuşma tanıma izni verilmedi. Amadeus ayarlarından konuşma tanımaya izin verin."])
      finish()
      return
    }
    watchStop()
    await capture()
  }

  private func capture() async {
    guard let locale = await DictationTranscriber.supportedLocale(equivalentTo: Locale(identifier: localeIdentifier)) else {
      emit(["error": "Desteklenmeyen dikte dili: \(localeIdentifier)"])
      finish()
      return
    }
    guard !stopRequested, !Task.isCancelled else {
      finish()
      return
    }
    let module = DictationTranscriber(locale: locale, preset: .progressiveShortDictation)
    let context = AnalysisContext()
    guard await installAssetsIfNeeded(for: module, locale: locale) else {
      finish()
      return
    }
    guard !stopRequested, !Task.isCancelled else {
      finish()
      return
    }
    let analyzer = SpeechAnalyzer(modules: [module])
    do {
      try await analyzer.setContext(context)
      guard !stopRequested, !Task.isCancelled else {
        finish()
        return
      }
      let engine = AVAudioEngine()
      let input = engine.inputNode
      let hardware = input.inputFormat(forBus: 0)
      guard hardware.sampleRate > 0 else {
        emit(["error": "Mikrofon formatı okunamadı."])
        finish()
        return
      }
      guard let speechFormat = await SpeechAnalyzer.bestAvailableAudioFormat(
        compatibleWith: [module],
        considering: hardware
      ) else {
        emit(["error": "Tanıyıcının ses formatı yok."])
        finish()
        return
      }
      guard !stopRequested, !Task.isCancelled else {
        finish()
        return
      }
      guard let converter = AVAudioConverter(from: hardware, to: speechFormat) else {
        emit(["error": "Ses dönüştürücü kurulamadı."])
        finish()
        return
      }
      try await analyzer.prepareToAnalyze(in: speechFormat)
      guard !stopRequested, !Task.isCancelled else {
        finish()
        return
      }
      let (stream, continuation) = AsyncStream<AnalyzerInput>.makeStream()
      inputContinuation = continuation
      self.engine = engine
      let deliver = DispatchQueue(label: "amadeus.voice.buffers")
      let levelThrottle = LevelEmissionThrottle()
      input.installTap(onBus: 0, bufferSize: 8192, format: hardware) { buffer, _ in
        if levelThrottle.shouldEmit() {
          emit(["level": normalizedMicrophoneLevel(buffer)])
        }
        guard let copy = copyBuffer(buffer) else { return }
        deliver.async {
          guard let converted = convert(copy, with: converter, to: speechFormat) else { return }
          continuation.yield(AnalyzerInput(buffer: converted))
        }
      }
      engine.prepare()
      try engine.start()
      self.analyzer = analyzer
      resultsTask = Task { await self.collect(module) }
      Task {
        do {
          try await analyzer.start(inputSequence: stream)
        } catch {
          self.handleAnalyzerStartFailure(error)
        }
      }
    } catch {
      emit(["error": error.localizedDescription])
      finish()
    }
  }

  private func handleAnalyzerStartFailure(_ error: Error) {
    guard !finished else { return }
    emit(["error": error.localizedDescription])
    stopFailed = true
    engine?.inputNode.removeTap(onBus: 0)
    engine?.stop()
    engine = nil
    inputContinuation?.finish()
    inputContinuation = nil
    analyzer = nil
    resultsTask?.cancel()
    resultsTask = nil
    finish()
  }

  private func collect(_ module: DictationTranscriber) async {
    do {
      for try await result in module.results {
        guard !stopFailed else { break }
        emit(["text": String(result.text.characters), "final": result.isFinal])
      }
    } catch {
      if !stopFailed {
        if stopRequested {
          resultsFailed = true
        } else {
          emit(["error": error.localizedDescription])
        }
      }
    }
    if !stopRequested { finish() }
  }

  private func watchStop() {
    Thread {
      while let line = readLine(strippingNewline: true) {
        if line == "stop" { break }
      }
      Task { @MainActor in await self.stop() }
    }.start()
  }

  private func microphoneIsAuthorized() async -> Bool {
    switch AVCaptureDevice.authorizationStatus(for: .audio) {
    case .authorized:
      return true
    case .notDetermined:
      return await withCheckedContinuation { continuation in
        AVCaptureDevice.requestAccess(for: .audio) { continuation.resume(returning: $0) }
      }
    case .denied, .restricted:
      return false
    @unknown default:
      return false
    }
  }

  private func installAssetsIfNeeded(for module: DictationTranscriber, locale: Locale) async -> Bool {
    let status = await AssetInventory.status(forModules: [module])
    guard !stopRequested, !Task.isCancelled else { return false }
    guard status != .installed else { return true }
    emit(["state": "installing"])

    guard status != .unsupported else {
      emitUnsupportedAssetError()
      return false
    }
    guard await reserveAssetLocale(locale) else { return false }
    guard !stopRequested, !Task.isCancelled else { return false }

    do {
      var currentStatus = status
      if currentStatus == .downloading {
        currentStatus = try await waitForAssetStatusChange(for: module)
      }

      switch currentStatus {
      case .installed:
        return true
      case .unsupported:
        emitUnsupportedAssetError()
        return false
      case .downloading:
        emitAssetInstallationTimeout()
        return false
      case .supported:
        return try await installAssetsWithRequest(for: module)
      @unknown default:
        emitUnknownAssetStatusError()
        return false
      }
    } catch {
      guard !stopRequested, !Task.isCancelled else { return false }
      emit(["error": "Dikte dili paketi indirilemedi: \(error.localizedDescription)"])
      return false
    }
  }

  private func reserveAssetLocale(_ locale: Locale) async -> Bool {
    let reservedLocales = await AssetInventory.reservedLocales
    guard !stopRequested, !Task.isCancelled else { return false }
    if reservedLocales.contains(locale) { return true }

    if reservedLocales.count >= AssetInventory.maximumReservedLocales {
      guard let localeToRelease = reservedLocales.first(where: { $0 != locale }) else {
        emit(["error": "Dikte dili paketi için yer ayrılamadı: bu uygulamanın dil paketi ayırma sınırı dolu."])
        return false
      }
      let released = await AssetInventory.release(reservedLocale: localeToRelease)
      guard released else {
        emit(["error": "Dikte dili paketi için ayrılmış yerel bırakılamadı: \(localeToRelease.identifier)."])
        return false
      }
      guard !stopRequested, !Task.isCancelled else { return false }
    }

    do {
      guard try await AssetInventory.reserve(locale: locale) else {
        await emitAssetReservationFailure("SDK ayırma isteğini kabul etmedi.")
        return false
      }
      guard !stopRequested, !Task.isCancelled else { return false }
      return true
    } catch {
      guard !stopRequested, !Task.isCancelled else { return false }
      await emitAssetReservationFailure(error.localizedDescription)
      return false
    }
  }

  private func emitAssetReservationFailure(_ details: String) async {
    let reservedLocales = await AssetInventory.reservedLocales
    guard !stopRequested, !Task.isCancelled else { return }
    if reservedLocales.count >= AssetInventory.maximumReservedLocales {
      emit(["error": "Dikte dili paketi için yer ayrılamadı: bu uygulamanın dil paketi ayırma sınırı dolu."])
    } else {
      emit(["error": "Dikte dili paketi için yer ayrılamadı: \(details)"])
    }
  }

  private func installAssetsWithRequest(for module: DictationTranscriber) async throws -> Bool {
    for _ in 0..<Self.assetInstallationRequestAttempts {
      try Task.checkCancellation()
      guard !stopRequested else { throw CancellationError() }
      guard let request = try await AssetInventory.assetInstallationRequest(supporting: [module]) else {
        let status = try await statusAfterMissingInstallationRequest(for: module)
        switch status {
        case .installed:
          return true
        case .unsupported:
          emitUnsupportedAssetError()
          return false
        case .downloading:
          emitAssetInstallationTimeout()
          return false
        case .supported:
          continue
        @unknown default:
          emitUnknownAssetStatusError()
          return false
        }
      }

      try Task.checkCancellation()
      guard !stopRequested else { throw CancellationError() }
      activeAssetInstallationRequest = request
      defer { activeAssetInstallationRequest = nil }
      try await request.downloadAndInstall()
      try Task.checkCancellation()
      guard !stopRequested else { throw CancellationError() }
      return true
    }

    emit(["error": "Dikte dili paketi kurulumu başlatılamadı. Yeniden deneyin."])
    return false
  }

  private func statusAfterMissingInstallationRequest(for module: DictationTranscriber) async throws -> AssetInventory.Status {
    let status = await AssetInventory.status(forModules: [module])
    guard status == .downloading else { return status }
    return try await waitForAssetStatusChange(for: module)
  }

  private func waitForAssetStatusChange(for module: DictationTranscriber) async throws -> AssetInventory.Status {
    let clock = ContinuousClock()
    let deadline = clock.now.advanced(by: Self.assetInstallationWaitTimeout)
    while clock.now < deadline {
      try Task.checkCancellation()
      guard !stopRequested else { throw CancellationError() }
      try await Task.sleep(for: Self.assetStatusPollInterval)
      let status = await AssetInventory.status(forModules: [module])
      try Task.checkCancellation()
      guard !stopRequested else { throw CancellationError() }
      if status != .downloading { return status }
    }
    return await AssetInventory.status(forModules: [module])
  }

  private func emitUnsupportedAssetError() {
    emit(["error": "Dikte dili paketi bu cihazda indirilemiyor."])
  }

  private func emitAssetInstallationTimeout() {
    emit(["error": "Dikte dili paketi 60 saniye içinde kurulmadı. Yeniden deneyin."])
  }

  private func emitUnknownAssetStatusError() {
    emit(["error": "Dikte dili paketi durumu tanınmıyor. Yeniden deneyin."])
  }

  private func stop() async {
    guard !finished else { return }
    stopRequested = true
    engine?.inputNode.removeTap(onBus: 0)
    engine?.stop()
    engine = nil
    inputContinuation?.finish()
    inputContinuation = nil
    let analyzer = self.analyzer
    self.analyzer = nil
    guard let analyzer else {
      activeAssetInstallationRequest?.progress.cancel()
      setupTask?.cancel()
      emit(["incomplete": true])
      finish()
      return
    }
    do {
      try await analyzer.finalizeAndFinishThroughEndOfInput()
    } catch {
      stopFailed = true
      emit(["incomplete": true])
      finish()
      return
    }
    await resultsTask?.value
    if resultsFailed {
      emit(["incomplete": true])
    }
    finish()
  }

  private func finish() {
    if finished { return }
    finished = true
    setupTask = nil
    finishContinuation?.resume()
    finishContinuation = nil
  }
}

private final class LevelEmissionThrottle: @unchecked Sendable {
  private let lock = NSLock()
  private var lastEmissionNanoseconds: UInt64 = 0
  private let minimumIntervalNanoseconds: UInt64 = 50_000_000

  func shouldEmit() -> Bool {
    lock.lock()
    defer { lock.unlock() }
    let now = DispatchTime.now().uptimeNanoseconds
    guard now &- lastEmissionNanoseconds >= minimumIntervalNanoseconds else { return false }
    lastEmissionNanoseconds = now
    return true
  }
}

private func normalizedMicrophoneLevel(_ buffer: AVAudioPCMBuffer) -> Float {
  guard let channels = buffer.floatChannelData else { return 0 }
  let sampleCount = Int(buffer.frameLength) * Int(buffer.format.channelCount)
  guard sampleCount > 0 else { return 0 }
  var sumOfSquares: Float = 0
  for channel in 0..<Int(buffer.format.channelCount) {
    for frame in 0..<Int(buffer.frameLength) {
      let sample = channels[channel][frame]
      sumOfSquares += sample * sample
    }
  }
  let rms = sqrt(sumOfSquares / Float(sampleCount))
  return min(1, max(0, rms * microphoneLevelNormalizationScale))
}

let speechRateMin: Float = 0.35
let speechRateMax: Float = 0.6
let speechRateDefault: Float = 0.5
let speechWaitSeconds: TimeInterval = 120

private let microphoneLevelNormalizationScale: Float = 4
private let outputLock = NSLock()

func emit(_ payload: Any) {
  guard JSONSerialization.isValidJSONObject(payload),
        let data = try? JSONSerialization.data(withJSONObject: payload),
        let line = String(data: data, encoding: .utf8) else { return }
  outputLock.lock()
  defer { outputLock.unlock() }
  print(line)
  fflush(stdout)
}

func printVoiceList() {
  let voices = AVSpeechSynthesisVoice.speechVoices().map { voice in
    [
      "id": voice.identifier,
      "name": voice.name,
      "language": voice.language,
    ]
  }
  emit(voices)
}

func speechSegments(from text: String, fallbackVoiceId: String) -> [[String: String]] {
  guard let data = text.data(using: .utf8),
        let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
        let raw = object["segments"] as? [[String: Any]] else {
    return [["text": text, "voiceId": fallbackVoiceId, "language": ""]]
  }
  return raw.compactMap { segment in
    guard let spoken = segment["text"] as? String else { return nil }
    return [
      "text": spoken,
      "voiceId": segment["voiceId"] as? String ?? "",
      "language": segment["language"] as? String ?? "",
    ]
  }
}

enum SpeechVoiceSelection: Equatable {
  case voiceID(String)
  case language(String)
}

func speechVoiceSelection(
  segment: [String: String],
  fallbackVoiceId: String?,
  defaultLanguage: String,
  availableVoiceIDs: Set<String>
) -> SpeechVoiceSelection {
  let language = segment["language"].flatMap { $0.isEmpty ? nil : $0 } ?? defaultLanguage
  if let voiceId = segment["voiceId"], !voiceId.isEmpty, voiceId != "-" {
    return availableVoiceIDs.contains(voiceId) ? .voiceID(voiceId) : .language(language)
  }
  if !language.lowercased().hasPrefix("en"),
    let fallbackVoiceId, !fallbackVoiceId.isEmpty, fallbackVoiceId != "-",
    availableVoiceIDs.contains(fallbackVoiceId) {
    return .voiceID(fallbackVoiceId)
  }
  return .language(language)
}

func resolveSpeechVoice(
  segment: [String: String],
  fallbackVoiceId: String?,
  defaultLanguage: String
) -> AVSpeechSynthesisVoice? {
  let voices = AVSpeechSynthesisVoice.speechVoices()
  let selection = speechVoiceSelection(
    segment: segment,
    fallbackVoiceId: fallbackVoiceId,
    defaultLanguage: defaultLanguage,
    availableVoiceIDs: Set(voices.map(\.identifier))
  )
  switch selection {
  case .voiceID(let identifier):
    return voices.first { $0.identifier == identifier }
  case .language(let language):
    return AVSpeechSynthesisVoice(language: language)
  }
}

final class Speaker: NSObject, AVSpeechSynthesizerDelegate {
  private let synth = AVSpeechSynthesizer()
  private var remaining = 0

  func speakAndRun(segments: [[String: String]], fallbackVoiceId: String, rate: Float) {
    let utterances = segments.compactMap { segment -> AVSpeechUtterance? in
      let text = segment["text"] ?? ""
      if text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { return nil }
      let utterance = AVSpeechUtterance(string: text)
      utterance.voice = resolveSpeechVoice(segment: segment, fallbackVoiceId: fallbackVoiceId,
        defaultLanguage: "tr-TR")
      utterance.rate = min(max(rate, speechRateMin), speechRateMax)
      return utterance
    }
    if utterances.isEmpty { return }
    synth.delegate = self
    remaining = utterances.count
    for utterance in utterances {
      synth.speak(utterance)
    }
    let deadline = Date().addingTimeInterval(speechWaitSeconds)
    while remaining > 0 && Date() < deadline {
      RunLoop.current.run(mode: .default, before: Date(timeIntervalSinceNow: 0.1))
    }
  }

  func speechSynthesizer(_ synthesizer: AVSpeechSynthesizer, didFinish utterance: AVSpeechUtterance) {
    remaining -= 1
  }

  func speechSynthesizer(_ synthesizer: AVSpeechSynthesizer, didCancel utterance: AVSpeechUtterance) {
    remaining -= 1
  }
}

func copyBuffer(_ buffer: AVAudioPCMBuffer) -> AVAudioPCMBuffer? {
  guard let copy = AVAudioPCMBuffer(pcmFormat: buffer.format, frameCapacity: buffer.frameLength) else {
    return nil
  }
  copy.frameLength = buffer.frameLength
  guard let source = buffer.floatChannelData, let destination = copy.floatChannelData else {
    return nil
  }
  let count = Int(buffer.frameLength)
  for channel in 0..<Int(buffer.format.channelCount) {
    destination[channel].update(from: source[channel], count: count)
  }
  return copy
}
