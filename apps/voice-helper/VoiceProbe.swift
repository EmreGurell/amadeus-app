import AVFAudio
import AVFoundation
import Foundation
import Speech

@main
struct VoiceProbe {
  static func main() async {
    if CommandLine.arguments.contains("vad-selftest") {
      guard LiveVoiceVAD.runSelfTest() else { fatalError("VAD self-test başarısız.") }
      return
    }
    if CommandLine.arguments.contains("listen") {
      ListenWindow.shared.open()
      return
    }
    if let liveAt = CommandLine.arguments.firstIndex(of: "live") {
      let locale = CommandLine.arguments.indices.contains(liveAt + 1) ? CommandLine.arguments[liveAt + 1] : "tr-TR"
      let engine = CommandLine.arguments.indices.contains(liveAt + 2) ? CommandLine.arguments[liveAt + 2] : "apple"
      let directory = CommandLine.arguments.indices.contains(liveAt + 3)
        ? CommandLine.arguments[liveAt + 3] : NSTemporaryDirectory()
      await LiveVoiceSession(localeIdentifier: locale, engineKind: engine, recordingsDirectory: directory).run()
      return
    }
    if CommandLine.arguments.contains("dictate") {
      let dictateIndex = CommandLine.arguments.firstIndex(of: "dictate") ?? CommandLine.arguments.endIndex
      let localeIndex = CommandLine.arguments.index(after: dictateIndex)
      let locale = CommandLine.arguments.indices.contains(localeIndex)
        ? CommandLine.arguments[localeIndex]
        : "tr-TR"
      await DictateSession(localeIdentifier: locale).run()
      return
    }
    if let recordAt = CommandLine.arguments.firstIndex(of: "record") {
      let pathIndex = recordAt + 1
      guard CommandLine.arguments.indices.contains(pathIndex) else {
        emit(["error": "Kayıt yolu belirtilmedi.", "incomplete": true])
        return
      }
      await RecordSession(path: CommandLine.arguments[pathIndex]).run()
      return
    }
    if CommandLine.arguments.contains("voices") {
      printVoiceList()
      return
    }
    if let speakAt = CommandLine.arguments.firstIndex(of: "speak") {
      let voiceId = CommandLine.arguments.indices.contains(speakAt + 1) ? CommandLine.arguments[speakAt + 1] : "-"
      let rate = CommandLine.arguments.indices.contains(speakAt + 2) ? Float(CommandLine.arguments[speakAt + 2]) ?? speechRateDefault : speechRateDefault
      var lines: [String] = []
      while let line = readLine() {
        lines.append(line)
      }
      let text = lines.joined(separator: "\n")
      let segments = speechSegments(from: text, fallbackVoiceId: voiceId)
      // MainActor.run never returns: the synthesizer callback needs this thread's
      // run loop, and awaiting the main actor holds that loop.
      let run = { Speaker().speakAndRun(segments: segments, fallbackVoiceId: voiceId, rate: rate) }
      if Thread.isMainThread {
        run()
      } else {
        DispatchQueue.main.sync(execute: run)
      }
      return
    }
    print("macos \(ProcessInfo.processInfo.operatingSystemVersionString)")
    print("speechTranscriberAvailable \(SpeechTranscriber.isAvailable)")
    await printLocales()
    await printDictationLocales()
    printRecognizerLocales()
    printVoices()
    let audioURL = URL(fileURLWithPath: CommandLine.arguments.dropFirst().first ?? "/tmp/amadeus-whisper/yelda-full.wav")
    guard FileManager.default.fileExists(atPath: audioURL.path) else {
      print("audio missing \(audioURL.path)")
      return
    }
    await transcribe(audioURL, label: "plain")
  }
}

func printLocales() async {
  let supported = await SpeechTranscriber.supportedLocales
  let installed = await SpeechTranscriber.installedLocales
  print("supported \(codes(supported))")
  print("installed \(codes(installed))")
  for identifier in ["tr-TR", "en-US"] {
    let locale = Locale(identifier: identifier)
    let match = await SpeechTranscriber.supportedLocale(equivalentTo: locale)
    let module = SpeechTranscriber(locale: match ?? locale, preset: .transcription)
    let status = await AssetInventory.status(forModules: [module])
    print("asset \(identifier) \(status)")
  }
}

func printDictationLocales() async {
  let supported = await DictationTranscriber.supportedLocales
  let installed = await DictationTranscriber.installedLocales
  print("dictationSupported \(codes(supported))")
  print("dictationInstalled \(codes(installed))")
}

func printRecognizerLocales() {
  let locales = SFSpeechRecognizer.supportedLocales()
  print("recognizer \(codes(Array(locales)))")
  for identifier in ["tr-TR", "en-US"] {
    let recognizer = SFSpeechRecognizer(locale: Locale(identifier: identifier))
    let onDevice = recognizer?.supportsOnDeviceRecognition ?? false
    print("recognizer \(identifier) available=\(recognizer?.isAvailable ?? false) onDevice=\(onDevice)")
  }
}

func printVoices() {
  let voices = AVSpeechSynthesisVoice.speechVoices().filter {
    $0.language.hasPrefix("tr") || $0.language.hasPrefix("en")
  }
  for voice in voices {
    print("voice \(voice.language) \(voice.name) quality=\(voice.quality.rawValue)")
  }
}

func transcribe(_ url: URL, label: String) async {
  let locale = await DictationTranscriber.supportedLocale(equivalentTo: Locale(identifier: "tr-TR"))
    ?? Locale(identifier: "tr-TR")
  let module = DictationTranscriber(locale: locale, preset: .progressiveShortDictation)
  let status = await AssetInventory.status(forModules: [module])
  print("dictationAsset \(label) \(status)")
  if status != .installed {
    await install(module)
  }
  do {
    let file = try AVAudioFile(forReading: url)
    let analyzer = try await SpeechAnalyzer(
      inputAudioFile: file,
      modules: [module],
      analysisContext: AnalysisContext(),
      finishAfterFile: true
    )
    var finals: [String] = []
    for try await result in module.results {
      let text = String(result.text.characters)
      print("partial \(label) final=\(result.isFinal) \(text)")
      if result.isFinal { finals.append(text) }
    }
    _ = analyzer
    let transcript = finals.joined(separator: " ")
    print("transcript \(label) \(transcript)")
  } catch {
    print("error \(label) \(error)")
  }
}

func install(_ module: DictationTranscriber) async {
  do {
    guard let request = try await AssetInventory.assetInstallationRequest(supporting: [module]) else {
      print("install unavailable")
      return
    }
    try await request.downloadAndInstall()
    print("install finished")
  } catch {
    print("install error \(error)")
  }
}

func codes(_ locales: [Locale]) -> String {
  let interesting = locales
    .map(\.identifier)
    .filter { $0.hasPrefix("tr") || $0.hasPrefix("en") }
    .sorted()
  return interesting.isEmpty ? "(no tr/en)" : interesting.joined(separator: ",")
}
