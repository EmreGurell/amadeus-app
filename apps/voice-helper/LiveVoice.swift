@preconcurrency import AVFAudio
import AVFoundation
import CoreMedia
import Foundation
import Speech

// Quiet frames and sustained flat levels feed the rolling baseline.
private let liveSpeechNoiseWindowDuration: TimeInterval = 3.0
private let liveSpeechNoisePercentile: Float = 0.2
private let liveSpeechThresholdOffsetDB: Float = 10
private let liveSpeechThresholdMinimumDBFS: Float = -60
private let liveSpeechInitialNoiseFloorDBFS: Float = -50
private let liveSpeechStartDuration: TimeInterval = 0.2
private let liveSpeechStartVariationDB: Float = 2.0
private let liveSpeechStableNoiseDuration: TimeInterval = 0.5
private let liveSpeechEndSilence: TimeInterval = 0.9
private let liveSpeechPrerollDuration: TimeInterval = 0.3
private let liveSpeechMaximumUtteranceDuration: TimeInterval = 30.0
private let liveSpeechCaptureStabilityWindowDuration: TimeInterval = 0.6
private let liveSpeechCaptureStabilityMaximumDeviationDB: Float = 3.0
private let liveSpeechCaptureBaselineAdaptationRate: TimeInterval = 0.2
private let liveSpeechPlaybackEchoTailDuration: TimeInterval = 0.3
private let liveSpeechPlaybackStartDuration: TimeInterval = 0.3
private let liveSpeechPlaybackThresholdMinimumDBFS: Float = -35
private let liveSpeechPlaybackLevelMarginRatio: Float = 0.12
private let liveSpeechNormalizedLevelMultiplier: Float = 4
private let liveAppleFinalResultWaitMilliseconds: Int = 1500
private let liveSpeechRateMinimum: Float = 0.35
private let liveSpeechRateMaximum: Float = 0.6
private let liveSpeechPlayerSampleRate: Double = 48_000

struct LiveVoiceVAD {
  enum Transition: Equatable {
    case speechStarted
    case speechEnded
  }

  private struct QuietWindow {
    var levelDBFS: Float
    var duration: TimeInterval
  }

  private struct CaptureRmsFrame {
    var levelDBFS: Float
    var duration: TimeInterval
  }

  private var quietWindows: [QuietWindow] = []
  private var quietDuration: TimeInterval = 0
  private var speechCandidateWindows: [QuietWindow] = []
  private var speechCandidateDuration: TimeInterval = 0
  private var speechCandidateRequiresPlaybackRule = false
  private var captureDuration: TimeInterval = 0
  private var silenceDuration: TimeInterval = 0
  private var captureRmsFrames: [CaptureRmsFrame] = []
  private var captureRmsWindowDuration: TimeInterval = 0
  private(set) var isCapturingSpeech = false

  var noiseFloorDBFS: Float {
    guard !quietWindows.isEmpty else { return liveSpeechInitialNoiseFloorDBFS }
    let levels = quietWindows.map(\.levelDBFS).sorted()
    let index = Int((Double(levels.count - 1) * Double(liveSpeechNoisePercentile)).rounded(.down))
    return levels[index]
  }

  var speechThresholdDBFS: Float {
    max(liveSpeechThresholdMinimumDBFS, noiseFloorDBFS + liveSpeechThresholdOffsetDB)
  }

  mutating func process(
    levelDBFS: Float,
    duration: TimeInterval,
    playbackLevel: Float? = nil
  ) -> Transition? {
    guard duration > 0 else { return nil }
    let level = levelDBFS.isFinite ? levelDBFS : -120
    if isCapturingSpeech {
      return processCaptureFrame(levelDBFS: level, duration: duration, playbackLevel: playbackLevel)
    }
    return processIdleFrame(levelDBFS: level, duration: duration, playbackLevel: playbackLevel)
  }

  private mutating func processCaptureFrame(
    levelDBFS: Float,
    duration: TimeInterval,
    playbackLevel: Float?
  ) -> Transition? {
    captureDuration += duration
    let threshold = playbackLevel.map { playbackSpeechThresholdDBFS(playbackLevel: $0) } ?? speechThresholdDBFS
    silenceDuration = levelDBFS >= threshold ? 0 : silenceDuration + duration
    if playbackLevel == nil {
      updateCaptureNoiseFloor(levelDBFS: levelDBFS, duration: duration)
    }
    return captureDuration >= liveSpeechMaximumUtteranceDuration
      || silenceDuration >= liveSpeechEndSilence ? .speechEnded : nil
  }

  private mutating func processIdleFrame(
    levelDBFS: Float,
    duration: TimeInterval,
    playbackLevel: Float?
  ) -> Transition? {
    if playbackLevel != nil && !speechCandidateRequiresPlaybackRule && speechCandidateDuration > 0 {
      resetSpeechCandidate()
    }
    let candidateRequiresPlaybackRule = playbackLevel != nil || speechCandidateRequiresPlaybackRule
    let candidateThreshold = candidateRequiresPlaybackRule
      ? playbackSpeechThresholdDBFS(playbackLevel: playbackLevel ?? 0)
      : speechThresholdDBFS
    guard levelDBFS >= candidateThreshold else {
      let discardAsPlayback = playbackLevel != nil || speechCandidateRequiresPlaybackRule
      resetSpeechCandidate()
      if !discardAsPlayback {
        recordQuietWindow(levelDBFS: levelDBFS, duration: duration)
      }
      return nil
    }

    speechCandidateRequiresPlaybackRule = candidateRequiresPlaybackRule
    speechCandidateWindows.append(QuietWindow(levelDBFS: levelDBFS, duration: duration))
    speechCandidateDuration += duration
    let candidateLevels = speechCandidateWindows.map(\.levelDBFS)
    let candidateVariation = (candidateLevels.max() ?? levelDBFS) - (candidateLevels.min() ?? levelDBFS)
    let requiredStartDuration = speechCandidateRequiresPlaybackRule
      ? liveSpeechPlaybackStartDuration : liveSpeechStartDuration
    if speechCandidateDuration >= requiredStartDuration,
      candidateVariation >= liveSpeechStartVariationDB {
      beginCapture()
      return .speechStarted
    }
    if speechCandidateDuration >= liveSpeechStableNoiseDuration {
      if !speechCandidateRequiresPlaybackRule {
        for window in speechCandidateWindows {
          recordQuietWindow(levelDBFS: window.levelDBFS, duration: window.duration)
        }
      }
      resetSpeechCandidate()
    }
    return nil
  }

  private mutating func beginCapture() {
    isCapturingSpeech = true
    captureDuration = liveSpeechPrerollDuration
    silenceDuration = 0
    captureRmsFrames.removeAll(keepingCapacity: true)
    captureRmsWindowDuration = 0
    resetSpeechCandidate()
  }

  mutating func finishCapture() {
    isCapturingSpeech = false
    resetSpeechCandidate()
    captureDuration = 0
    silenceDuration = 0
    captureRmsFrames.removeAll(keepingCapacity: true)
    captureRmsWindowDuration = 0
  }

  static func runSelfTest() -> Bool {
    let faintSpeech = faintSpeechSelfTest()
    let playbackEcho = playbackEchoSelfTest()
    let steadyNoise = steadyNoiseSelfTest()
    let highNoise = highNoiseSelfTest()
    let variableSpeech = variableSpeechSelfTest()
    let longSpeech = longSpeechSelfTest()
    let appleUtterances = LiveAppleUtteranceLedger.runSelfTest()
    let speechVoices = speechVoiceSelectionSelfTest()
    let speechBufferConversion = speechBufferConversionSelfTest()
    print("vad-selftest faint speech: baseline=-65.0 dBFS threshold=\(String(format: "%.1f", faintSpeech.threshold)) dBFS level=-52.0 dBFS \(faintSpeech.passed ? "detected" : "FAILED")")
    print("vad-selftest playback echo residue: normalized=0.03–0.07 threshold=\(String(format: "%.1f", playbackEcho.threshold)) dBFS duration=0.3 s \(playbackEcho.residueIgnored && playbackEcho.noiseFloorFrozen ? "ignored; baseline frozen" : "FAILED")")
    print("vad-selftest playback strong speech: normalized=0.22–0.32 duration=0.3 s \(playbackEcho.strongSpeechDetected ? "barge-in detected" : "FAILED")")
    print("vad-selftest no-play whisper: \(playbackEcho.whisperStillDetected ? "detected" : "FAILED")")
    print("vad-selftest constant noise: baseline=-50.0 dBFS threshold=-40.0 dBFS \(steadyNoise ? "ignored" : "FAILED")")
    print("vad-selftest high constant noise: input=35.0 s threshold=\(String(format: "%.1f", highNoise.threshold)) dBFS \(highNoise.passed ? "ignored without capture" : "FAILED")")
    print("vad-selftest variable speech: input=25.0 s utterances=\(variableSpeech.utterances) duration=\(String(format: "%.1f", variableSpeech.duration)) s \(variableSpeech.passed ? "kept intact" : "FAILED")")
    print("vad-selftest continuous speech: input=35.0 s utterance=\(String(format: "%.1f", longSpeech.duration)) s \(longSpeech.passed ? "cut at 30.0 s" : "FAILED")")
    print("vad-selftest Apple utterance finalization: \(appleUtterances ? "passed" : "FAILED")")
    print("vad-selftest speech voice selection: \(speechVoices ? "passed" : "FAILED")")
    print("vad-selftest speech buffer conversion (mono 22.05 kHz → player format): \(speechBufferConversion ? "passed" : "FAILED")")
    return faintSpeech.passed && playbackEcho.residueIgnored && playbackEcho.noiseFloorFrozen
      && playbackEcho.strongSpeechDetected && playbackEcho.whisperStillDetected
      && steadyNoise && highNoise.passed && variableSpeech.passed
      && longSpeech.passed && appleUtterances && speechVoices && speechBufferConversion
  }

  private static func speechBufferConversionSelfTest() -> Bool {
    guard let inputFormat = AVAudioFormat(
      commonFormat: .pcmFormatFloat32,
      sampleRate: 22_050,
      channels: 1,
      interleaved: false
    ), let outputFormat = liveSpeechPlayerFormat(),
      let converter = AVAudioConverter(from: inputFormat, to: outputFormat),
      let input = AVAudioPCMBuffer(pcmFormat: inputFormat, frameCapacity: 22_050),
      let samples = input.floatChannelData?[0] else { return false }
    input.frameLength = 22_050
    for frame in 0..<Int(input.frameLength) {
      samples[frame] = sin(Float(frame) * 0.05) * 0.2
    }
    guard let output = convert(input, with: converter, to: outputFormat) else { return false }
    let rms = firstChannelRMS(for: output) ?? 0
    let outputDuration = Double(output.frameLength) / outputFormat.sampleRate
    let passed = output.format.isEqual(outputFormat) && output.frameLength > 0
      && abs(outputDuration - 1.0) <= 0.03 && rms > 0.05 && rms < 0.2
    if !passed {
      print("vad-selftest speech conversion details: formatMatch=\(output.format.isEqual(outputFormat)) frames=\(output.frameLength) duration=\(outputDuration) rms=\(rms)")
    }
    return passed
  }

  private static func speechVoiceSelectionSelfTest() -> Bool {
    let availableVoiceIDs: Set<String> = ["english-selected", "turkish-selected"]
    let selectedEnglish = speechVoiceSelection(
      segment: ["voiceId": "english-selected", "language": "en-US"],
      fallbackVoiceId: "turkish-selected",
      defaultLanguage: "tr-TR",
      availableVoiceIDs: availableVoiceIDs
    ) == .voiceID("english-selected")
    let unavailableEnglish = speechVoiceSelection(
      segment: ["voiceId": "missing-english", "language": "en-US"],
      fallbackVoiceId: "turkish-selected",
      defaultLanguage: "tr-TR",
      availableVoiceIDs: availableVoiceIDs
    ) == .language("en-US")
    let segmentLanguageFallback = speechVoiceSelection(
      segment: ["language": "tr-TR"],
      fallbackVoiceId: "turkish-selected",
      defaultLanguage: "en-US",
      availableVoiceIDs: availableVoiceIDs
    ) == .voiceID("turkish-selected")
    let unavailableTurkish = speechVoiceSelection(
      segment: ["voiceId": "missing-turkish", "language": "tr-TR"],
      fallbackVoiceId: "turkish-selected",
      defaultLanguage: "en-US",
      availableVoiceIDs: availableVoiceIDs
    ) == .language("tr-TR")
    let defaultLanguage = speechVoiceSelection(
      segment: [:],
      fallbackVoiceId: nil,
      defaultLanguage: "en-GB",
      availableVoiceIDs: availableVoiceIDs
    ) == .language("en-GB")
    return selectedEnglish && unavailableEnglish && segmentLanguageFallback && unavailableTurkish && defaultLanguage
  }

  private static func faintSpeechSelfTest() -> (passed: Bool, threshold: Float) {
    var vad = LiveVoiceVAD()
    for _ in 0..<30 { _ = vad.process(levelDBFS: -65, duration: 0.1) }
    let threshold = vad.speechThresholdDBFS
    let levels: [Float] = [-52, -49, -53]
    let detected = levels.contains { vad.process(levelDBFS: $0, duration: 0.1) == .speechStarted }
    return (threshold == -55 && detected, threshold)
  }

  private static func playbackEchoSelfTest() -> (
    residueIgnored: Bool,
    noiseFloorFrozen: Bool,
    strongSpeechDetected: Bool,
    whisperStillDetected: Bool,
    threshold: Float
  ) {
    var echoVAD = LiveVoiceVAD()
    for _ in 0..<30 { _ = echoVAD.process(levelDBFS: -65, duration: 0.1) }
    let originalNoiseFloor = echoVAD.noiseFloorDBFS
    let playbackLevel: Float = 0.82
    let residualLevels: [Float] = [0.03, 0.05, 0.07, 0.04, 0.06]
    var residualStartedSpeech = false
    for index in 0..<40 {
      let levelDBFS = liveSpeechDBFS(normalizedLevel: residualLevels[index % residualLevels.count])
      if echoVAD.process(levelDBFS: levelDBFS, duration: 0.025, playbackLevel: playbackLevel) == .speechStarted {
        residualStartedSpeech = true
      }
    }
    for _ in 0..<12 {
      let levelDBFS = liveSpeechDBFS(normalizedLevel: 0.07)
      if echoVAD.process(levelDBFS: levelDBFS, duration: 0.025, playbackLevel: playbackLevel) == .speechStarted {
        residualStartedSpeech = true
      }
    }
    let noiseFloorFrozen = echoVAD.noiseFloorDBFS == originalNoiseFloor
    let residueIgnored = !residualStartedSpeech && !echoVAD.isCapturingSpeech
    let whisperStillDetected = [-52, -49, -53].contains {
      echoVAD.process(levelDBFS: Float($0), duration: 0.1) == .speechStarted
    }

    var strongSpeechVAD = LiveVoiceVAD()
    for _ in 0..<30 { _ = strongSpeechVAD.process(levelDBFS: -65, duration: 0.1) }
    let strongLevels: [Float] = [0.22, 0.32]
    var earlyStrongSpeechStarted = false
    for index in 0..<11 {
      let levelDBFS = liveSpeechDBFS(normalizedLevel: strongLevels[index % strongLevels.count])
      if strongSpeechVAD.process(levelDBFS: levelDBFS, duration: 0.025,
        playbackLevel: playbackLevel) == .speechStarted {
        earlyStrongSpeechStarted = true
      }
    }
    let finalLevelDBFS = liveSpeechDBFS(normalizedLevel: strongLevels[11 % strongLevels.count])
    let strongSpeechDetected = !earlyStrongSpeechStarted
      && strongSpeechVAD.process(levelDBFS: finalLevelDBFS, duration: 0.025,
        playbackLevel: playbackLevel) == .speechStarted
    return (
      residueIgnored,
      noiseFloorFrozen,
      strongSpeechDetected,
      whisperStillDetected,
      echoVAD.playbackSpeechThresholdDBFS(playbackLevel: playbackLevel)
    )
  }

  private static func steadyNoiseSelfTest() -> Bool {
    var vad = LiveVoiceVAD()
    let detected = (0..<40).contains { _ in vad.process(levelDBFS: -50, duration: 0.1) == .speechStarted }
    return !detected && vad.speechThresholdDBFS == -40
  }

  private static func highNoiseSelfTest() -> (passed: Bool, threshold: Float) {
    var vad = LiveVoiceVAD()
    var detected = false
    for _ in 0..<350 {
      if vad.process(levelDBFS: -35, duration: 0.1) == .speechStarted { detected = true }
    }
    let threshold = vad.speechThresholdDBFS
    return (!detected && !vad.isCapturingSpeech && vad.noiseFloorDBFS == -35 && threshold == -25, threshold)
  }

  private static func variableSpeechSelfTest() -> (passed: Bool, utterances: Int, duration: TimeInterval) {
    var vad = LiveVoiceVAD()
    for _ in 0..<100 { _ = vad.process(levelDBFS: -65, duration: 0.03) }
    let syllableLevels: [Float] = [-25, -28, -36, -22, -30, -38, -24, -32, -27, -35]
    let frameDuration: TimeInterval = 0.03
    var utterances = 0
    var utteranceDuration: TimeInterval = 0
    var endedEarly = false

    for frame in 0..<834 {
      let level: Float
      if frame % 167 >= 100 && frame % 167 < 107 {
        level = -90
      } else {
        level = syllableLevels[frame % syllableLevels.count]
      }
      let transition = vad.process(levelDBFS: level, duration: frameDuration)
      if transition == .speechStarted {
        utterances += 1
        utteranceDuration = liveSpeechPrerollDuration
      } else if vad.isCapturingSpeech {
        utteranceDuration += frameDuration
      }
      if transition == .speechEnded {
        endedEarly = true
        vad.finishCapture()
      }
    }

    let passed = utterances == 1 && !endedEarly && vad.isCapturingSpeech
      && utteranceDuration >= 25.0 && vad.noiseFloorDBFS == -65
    return (passed, utterances, utteranceDuration)
  }

  private static func longSpeechSelfTest() -> (passed: Bool, duration: TimeInterval) {
    var vad = LiveVoiceVAD()
    for _ in 0..<30 { _ = vad.process(levelDBFS: -65, duration: 0.1) }
    let levels: [Float] = [-45, -52]
    var duration: TimeInterval = 0
    var trackingFirstUtterance = false
    var ended = false
    for index in 0..<350 {
      let transition = vad.process(levelDBFS: levels[index % levels.count], duration: 0.1)
      if !trackingFirstUtterance, duration == 0, transition == .speechStarted {
        duration = liveSpeechPrerollDuration
        trackingFirstUtterance = true
      } else if trackingFirstUtterance {
        duration += 0.1
        if transition == .speechEnded {
          ended = true
          trackingFirstUtterance = false
          vad.finishCapture()
        }
      }
    }
    let passed = ended && abs(duration - liveSpeechMaximumUtteranceDuration) <= 0.1
    return (passed, duration)
  }

  private mutating func resetSpeechCandidate() {
    speechCandidateWindows.removeAll(keepingCapacity: true)
    speechCandidateDuration = 0
    speechCandidateRequiresPlaybackRule = false
  }

  private func playbackSpeechThresholdDBFS(playbackLevel: Float) -> Float {
    let safePlaybackLevel = playbackLevel.isFinite ? min(1, max(0, playbackLevel)) : 0
    let playbackMarginLevel = safePlaybackLevel * liveSpeechPlaybackLevelMarginRatio
    return max(max(speechThresholdDBFS, liveSpeechPlaybackThresholdMinimumDBFS),
      liveSpeechDBFS(normalizedLevel: playbackMarginLevel))
  }

  private mutating func updateCaptureNoiseFloor(levelDBFS: Float, duration: TimeInterval) {
    captureRmsFrames.append(CaptureRmsFrame(levelDBFS: levelDBFS, duration: duration))
    captureRmsWindowDuration += duration
    while captureRmsWindowDuration > liveSpeechCaptureStabilityWindowDuration,
      !captureRmsFrames.isEmpty {
      let excess = captureRmsWindowDuration - liveSpeechCaptureStabilityWindowDuration
      if captureRmsFrames[0].duration <= excess {
        captureRmsWindowDuration -= captureRmsFrames.removeFirst().duration
      } else {
        captureRmsFrames[0].duration -= excess
        captureRmsWindowDuration -= excess
      }
    }

    guard captureRmsWindowDuration >= liveSpeechCaptureStabilityWindowDuration - 0.000_001,
      let stableLevel = stableCaptureLevelDBFS() else { return }
    recordQuietWindow(levelDBFS: stableLevel, duration: duration * liveSpeechCaptureBaselineAdaptationRate)
  }

  private func stableCaptureLevelDBFS() -> Float? {
    let duration = captureRmsFrames.reduce(0) { $0 + $1.duration }
    guard duration > 0 else { return nil }
    let mean = captureRmsFrames.reduce(0.0) {
      $0 + Double($1.levelDBFS) * $1.duration
    } / duration
    let meanSquare = captureRmsFrames.reduce(0.0) {
      $0 + Double($1.levelDBFS) * Double($1.levelDBFS) * $1.duration
    } / duration
    let standardDeviation = sqrt(max(0, meanSquare - mean * mean))
    guard standardDeviation < Double(liveSpeechCaptureStabilityMaximumDeviationDB) else { return nil }
    return Float(mean)
  }

  private mutating func recordQuietWindow(levelDBFS: Float, duration: TimeInterval) {
    quietWindows.append(QuietWindow(levelDBFS: levelDBFS, duration: duration))
    quietDuration += duration
    while quietDuration > liveSpeechNoiseWindowDuration, !quietWindows.isEmpty {
      let excess = quietDuration - liveSpeechNoiseWindowDuration
      if quietWindows[0].duration <= excess {
        quietDuration -= quietWindows.removeFirst().duration
      } else {
        quietWindows[0].duration -= excess
        quietDuration -= excess
      }
    }
  }
}

private struct LiveAppleUtteranceLedger {
  struct Result {
    let start: TimeInterval
    let end: TimeInterval
    let text: String
    let isFinal: Bool
  }

  private struct Utterance {
    let id: UInt64
    let start: TimeInterval
    var end: TimeInterval?
    var interimText: String?
    var finalText: String?
    var resolvedText: String?
  }

  private struct ClosedRange {
    let start: TimeInterval
    let end: TimeInterval
  }

  private var nextID: UInt64 = 0
  private var utterances: [Utterance] = []
  private var unmatchedResults: [Result] = []
  private var closedRanges: [ClosedRange] = []

  mutating func begin(start: TimeInterval, currentTime: TimeInterval) -> UInt64 {
    let id = nextID
    nextID &+= 1
    utterances.append(Utterance(id: id, start: start, end: nil,
      interimText: nil, finalText: nil, resolvedText: nil))
    let buffered = unmatchedResults
    unmatchedResults.removeAll(keepingCapacity: true)
    for result in buffered {
      apply(result, currentTime: currentTime)
    }
    discardExpiredRanges(currentTime: currentTime)
    return id
  }

  mutating func receive(_ result: Result, currentTime: TimeInterval) -> [String] {
    guard result.start.isFinite, result.end.isFinite, result.end > result.start else { return [] }
    guard let index = matchingUtterance(for: result, currentTime: currentTime) else {
      if !matchesClosedRange(result) { unmatchedResults.append(result) }
      discardExpiredRanges(currentTime: currentTime)
      return []
    }
    if closedRangeOverlap(for: result) >= utteranceOverlap(for: result, index: index, currentTime: currentTime) {
      return []
    }
    apply(result, to: index)
    return drainResolved()
  }

  mutating func finish(id: UInt64, end: TimeInterval) -> [String] {
    guard let index = utterances.firstIndex(where: { $0.id == id }) else { return [] }
    utterances[index].end = end
    if let finalText = utterances[index].finalText {
      utterances[index].resolvedText = finalText
    }
    return drainResolved()
  }

  func needsFinalResult(for id: UInt64) -> Bool {
    guard let utterance = utterances.first(where: { $0.id == id }) else { return false }
    return utterance.end != nil && utterance.finalText == nil && utterance.resolvedText == nil
  }

  mutating func expire(id: UInt64) -> [String] {
    guard let index = utterances.firstIndex(where: { $0.id == id }),
      utterances[index].end != nil, utterances[index].resolvedText == nil else { return [] }
    utterances[index].resolvedText = utterances[index].finalText ?? utterances[index].interimText ?? ""
    return drainResolved()
  }

  mutating func finishAll() -> [String] {
    for index in utterances.indices where utterances[index].resolvedText == nil {
      utterances[index].end = utterances[index].end ?? utterances[index].start
      utterances[index].resolvedText = utterances[index].finalText ?? utterances[index].interimText ?? ""
    }
    return drainResolved()
  }

  static func runSelfTest() -> Bool {
    var ledger = LiveAppleUtteranceLedger()
    let first = ledger.begin(start: 0.0, currentTime: 0.3)
    _ = ledger.receive(Result(start: 0.2, end: 0.8, text: "ilk ara sonuç", isFinal: false), currentTime: 1.0)
    let firstClose = ledger.finish(id: first, end: 1.0)
    let second = ledger.begin(start: 1.1, currentTime: 1.3)
    _ = ledger.receive(Result(start: 1.2, end: 1.7, text: "ikinci final", isFinal: true), currentTime: 1.8)
    let secondClose = ledger.finish(id: second, end: 1.9)
    let timedOut = ledger.expire(id: first)
    let lateRevision = ledger.receive(
      Result(start: 0.2, end: 0.8, text: "ilk düzeltilmiş sonuç", isFinal: true), currentTime: 2.0
    )

    var finalLedger = LiveAppleUtteranceLedger()
    let finalID = finalLedger.begin(start: 0.0, currentTime: 0.3)
    _ = finalLedger.receive(Result(start: 0.2, end: 0.8, text: "ara sonuç", isFinal: false), currentTime: 1.0)
    _ = finalLedger.finish(id: finalID, end: 1.0)
    let finalResult = finalLedger.receive(
      Result(start: 0.2, end: 0.8, text: "son final", isFinal: true), currentTime: 1.2
    )

    return firstClose.isEmpty && secondClose.isEmpty
      && timedOut == ["ilk ara sonuç", "ikinci final"] && lateRevision.isEmpty
      && finalResult == ["son final"]
  }

  private mutating func apply(_ result: Result, currentTime: TimeInterval) {
    guard let index = matchingUtterance(for: result, currentTime: currentTime) else {
      if !matchesClosedRange(result) { unmatchedResults.append(result) }
      return
    }
    if closedRangeOverlap(for: result) >= utteranceOverlap(for: result, index: index, currentTime: currentTime) {
      return
    }
    apply(result, to: index)
  }

  private mutating func apply(_ result: Result, to index: Int) {
    guard utterances[index].resolvedText == nil else { return }
    if result.isFinal {
      utterances[index].finalText = result.text
      if utterances[index].end != nil { utterances[index].resolvedText = result.text }
    } else if utterances[index].finalText == nil {
      utterances[index].interimText = result.text
    }
  }

  private func matchingUtterance(for result: Result, currentTime: TimeInterval) -> Int? {
    var bestIndex: Int?
    var bestOverlap: TimeInterval = 0
    for index in utterances.indices {
      let overlap = utteranceOverlap(for: result, index: index, currentTime: currentTime)
      if overlap > bestOverlap {
        bestOverlap = overlap
        bestIndex = index
      }
    }
    return bestIndex
  }

  private func matchesClosedRange(_ result: Result) -> Bool {
    closedRangeOverlap(for: result) > 0
  }

  private func closedRangeOverlap(for result: Result) -> TimeInterval {
    closedRanges.reduce(0) { best, range in
      max(best, min(result.end, range.end) - max(result.start, range.start))
    }
  }

  private func utteranceOverlap(for result: Result, index: Int, currentTime: TimeInterval) -> TimeInterval {
    let utterance = utterances[index]
    let end = utterance.end ?? max(currentTime, result.end)
    return min(result.end, end) - max(result.start, utterance.start)
  }

  private mutating func drainResolved() -> [String] {
    var texts: [String] = []
    while let first = utterances.first, let text = first.resolvedText {
      utterances.removeFirst()
      if let end = first.end { closedRanges.append(ClosedRange(start: first.start, end: end)) }
      if !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { texts.append(text) }
    }
    return texts
  }

  private mutating func discardExpiredRanges(currentTime: TimeInterval) {
    let retention = liveSpeechMaximumUtteranceDuration
      + TimeInterval(liveAppleFinalResultWaitMilliseconds) / 1000
    closedRanges.removeAll { currentTime - $0.end > retention }
    unmatchedResults.removeAll { currentTime - $0.end > retention }
  }
}

private struct LiveVoiceAudioFrame {
  let buffer: AVAudioPCMBuffer
  let appleTimeRange: CMTimeRange?
}

@MainActor
final class LiveVoiceSession {
  private let localeIdentifier: String
  private let engineKind: String
  private let recordingsDirectory: URL
  private let audioEngine = AVAudioEngine()
  private let speechPlayer = AVAudioPlayerNode()
  private let synthesizer = AVSpeechSynthesizer()
  private let inputDeliveryQueue = DispatchQueue(label: "amadeus.live.input")
  private let utteranceWriteQueue = DispatchQueue(label: "amadeus.live.utterance-write")
  private var analyzer: SpeechAnalyzer?
  private var analyzerInput: AsyncStream<AnalyzerInput>.Continuation?
  private var analyzerResults: Task<Void, Never>?
  private var analyzerStart: Task<Void, Never>?
  private var analyzerChannelConverter: AVAudioConverter?
  private var analyzerConverter: AVAudioConverter?
  private var analyzerFormat: AVAudioFormat?
  private var recorderFormat: AVAudioFormat?
  private var recorderConverter: AVAudioConverter?
  private var preRoll: [LiveVoiceAudioFrame] = []
  private var speechBuffers: [LiveVoiceAudioFrame] = []
  private var voiceActivity = LiveVoiceVAD()
  private var microphoneMuted = false
  private var appleInputTime = CMTime.zero
  private var appleUtteranceLedger = LiveAppleUtteranceLedger()
  private var activeAppleUtteranceID: UInt64?
  private var speechQueue: [[String: String]] = []
  private var speechPlaybackFormat: AVAudioFormat?
  private var speechBufferConverter: AVAudioConverter?
  private var speechConverterInputFormat: AVAudioFormat?
  private let speechPlaybackMeter = LiveSpeechPlaybackMeter()
  private var speechIndex = 0
  private var pendingSpeechBuffers = 0
  private var speechSegmentFinished = false
  private var speechGeneration: UInt64 = 0
  private var speechRate: Float = speechRateDefault
  private var isSpeaking = false
  private var stopContinuation: CheckedContinuation<Void, Never>?

  init(localeIdentifier: String, engineKind: String, recordingsDirectory: String) {
    self.localeIdentifier = localeIdentifier
    self.engineKind = engineKind
    self.recordingsDirectory = URL(fileURLWithPath: recordingsDirectory, isDirectory: true)
  }

  func run() async {
    do {
      guard await microphoneIsAuthorized() else {
        throw LiveVoiceError("Mikrofon izni verilmedi. Amadeus ayarlarından mikrofon erişimine izin verin.")
      }
      if engineKind == "apple",
        await requestSpeechRecognitionAuthorization() != .authorized {
        throw LiveVoiceError("Konuşma tanıma izni verilmedi. Amadeus ayarlarından konuşma tanımaya izin verin.")
      }
      try FileManager.default.createDirectory(at: recordingsDirectory, withIntermediateDirectories: true)
      try await startAudio()
      emit(["ready": true])
      await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
        stopContinuation = continuation
        watchCommands()
      }
      await stopAudio()
    } catch {
      emit(["error": error.localizedDescription])
      await stopAudio()
    }
  }

  private func startAudio() async throws {
    let input = audioEngine.inputNode
    // Voice processing must not create the output graph after it is enabled; that can fail with -10875.
    _ = audioEngine.outputNode
    let mainMixer = audioEngine.mainMixerNode
    try input.setVoiceProcessingEnabled(true)
    let hardwareFormat = input.inputFormat(forBus: 0)
    guard hardwareFormat.sampleRate > 0 else { throw LiveVoiceError("Mikrofon biçimi okunamadı.") }
    guard let speechFormat = liveSpeechPlayerFormat() else {
      throw LiveVoiceError("Sesli okuma player biçimi oluşturulamadı.")
    }
    if engineKind == "apple" { try await startAppleTranscriber(hardwareFormat: hardwareFormat) }
    if engineKind == "whisper" { try configureUtteranceRecorder(hardwareFormat: hardwareFormat) }
    speechPlaybackFormat = speechFormat
    audioEngine.attach(speechPlayer)
    audioEngine.connect(speechPlayer, to: mainMixer, format: speechFormat)
    installMicrophoneTap(input, format: hardwareFormat)
    installSpeechLevelTap()
    audioEngine.prepare()
    try audioEngine.start()
  }

  private func startAppleTranscriber(hardwareFormat: AVAudioFormat) async throws {
    guard let locale = await DictationTranscriber.supportedLocale(
      equivalentTo: Locale(identifier: localeIdentifier)
    ) else { throw LiveVoiceError("Desteklenmeyen dikte dili: \(localeIdentifier)") }
    let module = DictationTranscriber(locale: locale, preset: .progressiveShortDictation)
    try await installAppleSpeechAssets(for: module)
    let analyzerSourceFormat = try prepareAppleAnalyzerSourceFormat(from: hardwareFormat)
    guard let format = await SpeechAnalyzer.bestAvailableAudioFormat(
      compatibleWith: [module], considering: analyzerSourceFormat
    ) else { throw LiveVoiceError("Apple konuşma tanıyıcısının ses biçimi yok.") }
    guard let converter = AVAudioConverter(from: analyzerSourceFormat, to: format) else {
      throw LiveVoiceError("Apple konuşma tanıyıcısı için ses dönüştürücü kurulamadı.")
    }
    let analyzer = SpeechAnalyzer(modules: [module])
    try await analyzer.prepareToAnalyze(in: format)
    let (stream, continuation) = AsyncStream<AnalyzerInput>.makeStream()
    self.analyzer = analyzer
    analyzerInput = continuation
    analyzerConverter = converter
    analyzerFormat = format
    analyzerResults = Task { await collectAppleResults(module) }
    analyzerStart = Task {
      do { try await analyzer.start(inputSequence: stream) }
      catch { reportError(error.localizedDescription) }
    }
  }

  private func installAppleSpeechAssets(for module: DictationTranscriber) async throws {
    let status = await AssetInventory.status(forModules: [module])
    guard status != .installed else { return }
    emit(["state": "installing"])
    guard let request = try await AssetInventory.assetInstallationRequest(supporting: [module]) else {
      throw LiveVoiceError("Apple konuşma paketi bu dil için kullanılamıyor.")
    }
    try await request.downloadAndInstall()
  }

  private func prepareAppleAnalyzerSourceFormat(from hardwareFormat: AVAudioFormat) throws -> AVAudioFormat {
    guard hardwareFormat.channelCount > 1 else { return hardwareFormat }
    guard let monoFormat = AVAudioFormat(
      commonFormat: .pcmFormatFloat32,
      sampleRate: hardwareFormat.sampleRate,
      channels: 1,
      interleaved: false
    ), let converter = AVAudioConverter(from: hardwareFormat, to: monoFormat) else {
      throw LiveVoiceError("Apple konuşma tanıyıcısı için mono ses dönüştürücü kurulamadı.")
    }
    converter.channelMap = [NSNumber(value: 0)]
    analyzerChannelConverter = converter
    return monoFormat
  }

  private func collectAppleResults(_ module: DictationTranscriber) async {
    do {
      for try await result in module.results {
        let value = String(result.text.characters)
        let start = CMTimeGetSeconds(result.range.start)
        let end = CMTimeGetSeconds(CMTimeRangeGetEnd(result.range))
        let output = appleUtteranceLedger.receive(
          LiveAppleUtteranceLedger.Result(start: start, end: end, text: value, isFinal: result.isFinal),
          currentTime: CMTimeGetSeconds(appleInputTime)
        )
        emitAppleUtterances(output)
      }
    } catch {
      if !Task.isCancelled { reportError(error.localizedDescription) }
    }
  }

  private func configureUtteranceRecorder(hardwareFormat: AVAudioFormat) throws {
    guard let output = AVAudioFormat(commonFormat: .pcmFormatInt16, sampleRate: 16_000,
      channels: 1, interleaved: true),
      let converter = AVAudioConverter(from: hardwareFormat, to: output) else {
      throw LiveVoiceError("Whisper için ses dönüştürücü kurulamadı.")
    }
    mapVoiceProcessingInputToFirstChannel(converter, inputFormat: hardwareFormat, outputFormat: output)
    recorderFormat = output
    recorderConverter = converter
  }

  private func mapVoiceProcessingInputToFirstChannel(
    _ converter: AVAudioConverter,
    inputFormat: AVAudioFormat,
    outputFormat: AVAudioFormat
  ) {
    guard inputFormat.channelCount > 1 else { return }
    // Voice processing puts its processed microphone signal on channel zero; the other channels are auxiliary.
    converter.channelMap = Array(repeating: NSNumber(value: 0), count: Int(outputFormat.channelCount))
  }

  private func installMicrophoneTap(_ input: AVAudioInputNode, format: AVAudioFormat) {
    input.installTap(onBus: 0, bufferSize: 1024, format: format) { [weak self] buffer, _ in
      guard let copy = copyBuffer(buffer) else { return }
      self?.inputDeliveryQueue.async {
        Task { @MainActor [weak self] in self?.consumeMicrophone(copy) }
      }
    }
  }

  private func consumeMicrophone(_ buffer: AVAudioPCMBuffer) {
    emitMicrophoneLevel(buffer)
    guard !microphoneMuted else { return }
    let frame = LiveVoiceAudioFrame(buffer: buffer, appleTimeRange: sendToAppleTranscriber(buffer))
    updateVoiceActivity(frame)
  }

  private func sendToAppleTranscriber(_ buffer: AVAudioPCMBuffer) -> CMTimeRange? {
    guard engineKind == "apple", let converter = analyzerConverter, let format = analyzerFormat,
      let continuation = analyzerInput else { return nil }
    let source: AVAudioPCMBuffer
    if let channelConverter = analyzerChannelConverter {
      guard let mono = convert(buffer, with: channelConverter, to: channelConverter.outputFormat) else { return nil }
      source = mono
    } else {
      source = buffer
    }
    guard let converted = convert(source, with: converter, to: format) else { return nil }
    let start = appleInputTime
    let duration = CMTime(seconds: Double(converted.frameLength) / format.sampleRate, preferredTimescale: 1_000_000_000)
    let range = CMTimeRange(start: start, duration: duration)
    continuation.yield(AnalyzerInput(buffer: converted, bufferStartTime: start))
    appleInputTime = CMTimeAdd(start, duration)
    return range
  }

  private func updateVoiceActivity(_ frame: LiveVoiceAudioFrame) {
    let buffer = frame.buffer
    let duration = Double(buffer.frameLength) / buffer.format.sampleRate
    switch voiceActivity.process(
      levelDBFS: decibels(for: buffer),
      duration: duration,
      playbackLevel: speechPlaybackMeter.playbackLevelForEchoGuard()
    ) {
    case .speechStarted:
      preRoll.append(frame)
      trimPreroll()
      speechBuffers = preRoll
      preRoll.removeAll(keepingCapacity: true)
      if engineKind == "apple" { beginAppleUtterance() }
      emit(["speech": "start"])
      if isSpeaking {
        stopSpeechPlayback()
        emit(["barge_in": true])
      }
    case .speechEnded:
      speechBuffers.append(frame)
      finishUtterance()
    case nil:
      if voiceActivity.isCapturingSpeech {
        speechBuffers.append(frame)
      } else {
        preRoll.append(frame)
        trimPreroll()
      }
    }
  }

  private func trimPreroll() {
    let maximumFrames = Int(liveSpeechPrerollDuration * (audioEngine.inputNode.inputFormat(forBus: 0).sampleRate))
    while preRoll.reduce(0, { $0 + Int($1.buffer.frameLength) }) > maximumFrames && preRoll.count > 1 {
      preRoll.removeFirst()
    }
  }

  private func finishUtterance() {
    guard voiceActivity.isCapturingSpeech else { return }
    let frames = speechBuffers
    speechBuffers.removeAll(keepingCapacity: true)
    voiceActivity.finishCapture()
    preRoll.removeAll(keepingCapacity: true)
    emit(["speech": "end"])
    guard !frames.isEmpty else { return }
    if engineKind == "whisper" {
      saveWhisperUtterance(frames.map(\.buffer))
    } else if let id = activeAppleUtteranceID {
      activeAppleUtteranceID = nil
      let end = frames.last?.appleTimeRange.map { CMTimeGetSeconds(CMTimeRangeGetEnd($0)) }
        ?? CMTimeGetSeconds(appleInputTime)
      emitAppleUtterances(appleUtteranceLedger.finish(id: id, end: end))
      if appleUtteranceLedger.needsFinalResult(for: id) { awaitAppleFinalResult(for: id) }
    }
  }

  private func saveWhisperUtterance(_ buffers: [AVAudioPCMBuffer]) {
    guard let format = recorderFormat, let converter = recorderConverter else { return }
    let writer = LiveUtteranceWriter(directory: recordingsDirectory, format: format, converter: converter)
    let batch = LiveAudioBufferBatch(buffers)
    utteranceWriteQueue.async {
      do { emit(["utterance": try writer.write(batch.buffers).path]) }
      catch { emit(["error": "Söz kaydedilemedi: \(error.localizedDescription)"]) }
    }
  }

  private func beginAppleUtterance() {
    let start = speechBuffers.compactMap(\.appleTimeRange).first?.start ?? appleInputTime
    activeAppleUtteranceID = appleUtteranceLedger.begin(
      start: CMTimeGetSeconds(start),
      currentTime: CMTimeGetSeconds(appleInputTime)
    )
  }

  private func awaitAppleFinalResult(for id: UInt64) {
    Task { @MainActor [weak self] in
      try? await Task.sleep(for: .milliseconds(liveAppleFinalResultWaitMilliseconds))
      guard let self, !Task.isCancelled else { return }
      self.emitAppleUtterances(self.appleUtteranceLedger.expire(id: id))
    }
  }

  private func emitAppleUtterances(_ utterances: [String]) {
    for utterance in utterances where !utterance.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
      emit(["utterance_text": utterance])
    }
  }

  private func installSpeechLevelTap() {
    let playbackMeter = speechPlaybackMeter
    speechPlayer.installTap(onBus: 0, bufferSize: 512, format: nil) { buffer, _ in
      let level = normalizedLiveVoiceLevel(buffer)
      playbackMeter.recordPlaybackLevel(level)
      guard levelThrottleSpeech.shouldEmit() else { return }
      emit(["level": level, "source": "speech"])
    }
  }

  private func emitMicrophoneLevel(_ buffer: AVAudioPCMBuffer) {
    guard levelThrottleMic.shouldEmit() else { return }
    emit(["level": microphoneMuted ? 0 : normalizedLiveVoiceLevel(buffer), "source": "mic"])
  }

  private func speak(_ rawSegments: [[String: Any]], rate: Float) {
    stopSpeechPlayback()
    speechRate = min(liveSpeechRateMaximum, max(liveSpeechRateMinimum, rate))
    speechQueue = rawSegments.compactMap { segment in
      guard let text = segment["text"] as? String, !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else {
        return nil
      }
      return ["text": text, "voiceId": segment["voiceId"] as? String ?? "",
        "language": segment["language"] as? String ?? ""]
    }
    speechIndex = 0
    speakNextSegment()
  }

  private func speakNextSegment() {
    guard speechIndex < speechQueue.count else { finishSpeechPlayback(); return }
    let segment = speechQueue[speechIndex]
    speechIndex += 1
    let utterance = AVSpeechUtterance(string: segment["text"] ?? "")
    utterance.voice = voice(for: segment)
    utterance.rate = speechRate
    speechSegmentFinished = false
    let generation = speechGeneration
    synthesizer.write(utterance) { [weak self] buffer in
      guard let pcm = buffer as? AVAudioPCMBuffer else { return }
      Task { @MainActor [weak self] in
        guard let self, self.speechGeneration == generation else { return }
        if pcm.frameLength == 0 { self.speechSegmentFinished = true; self.finishSegmentIfReady(); return }
        self.scheduleSpeechBuffer(pcm, generation: generation)
      }
    }
  }

  private func scheduleSpeechBuffer(_ buffer: AVAudioPCMBuffer, generation: UInt64) {
    guard let converted = convertSpeechBuffer(buffer) else {
      writeSpeechDiagnostic("buffer conversion failed", sourceFormat: buffer.format)
      return
    }
    pendingSpeechBuffers += 1
    if !isSpeaking {
      isSpeaking = true
      speechPlaybackMeter.setSpeaking(true)
      emit(["speaking": true])
    }
    if !speechPlayer.isPlaying { speechPlayer.play() }
    speechPlayer.scheduleBuffer(converted, completionCallbackType: .dataPlayedBack) { [weak self] _ in
      Task { @MainActor [weak self] in
        guard let self, self.speechGeneration == generation else { return }
        self.pendingSpeechBuffers = max(0, self.pendingSpeechBuffers - 1)
        self.finishSegmentIfReady()
      }
    }
  }

  private func convertSpeechBuffer(_ buffer: AVAudioPCMBuffer) -> AVAudioPCMBuffer? {
    guard let outputFormat = speechPlaybackFormat else { return nil }
    if speechBufferConverter == nil || speechConverterInputFormat?.isEqual(buffer.format) != true {
      guard let converter = AVAudioConverter(from: buffer.format, to: outputFormat) else {
        speechBufferConverter = nil
        speechConverterInputFormat = nil
        return nil
      }
      speechBufferConverter = converter
      speechConverterInputFormat = buffer.format
    }
    guard let converter = speechBufferConverter else { return nil }
    return convert(buffer, with: converter, to: outputFormat)
  }

  private func writeSpeechDiagnostic(_ reason: String, sourceFormat: AVAudioFormat) {
    let line = "live speech: \(reason) (source=\(sourceFormat), player=\(speechPlaybackFormat.map(String.init(describing:)) ?? "unavailable"))\n"
    FileHandle.standardError.write(Data(line.utf8))
  }

  private func finishSegmentIfReady() {
    guard speechSegmentFinished, pendingSpeechBuffers == 0 else { return }
    speakNextSegment()
  }

  private func finishSpeechPlayback() {
    if isSpeaking {
      isSpeaking = false
      speechPlaybackMeter.setSpeaking(false)
      emit(["speaking": false])
    }
    speechQueue.removeAll(keepingCapacity: true)
  }

  private func stopSpeechPlayback() {
    speechGeneration &+= 1
    synthesizer.stopSpeaking(at: .immediate)
    speechPlayer.stop()
    speechBufferConverter?.reset()
    speechBufferConverter = nil
    speechConverterInputFormat = nil
    pendingSpeechBuffers = 0
    speechSegmentFinished = false
    finishSpeechPlayback()
  }

  private func voice(for segment: [String: String]) -> AVSpeechSynthesisVoice? {
    resolveSpeechVoice(segment: segment, fallbackVoiceId: nil, defaultLanguage: localeIdentifier)
  }

  private func handleCommand(_ command: [String: Any]) {
    switch command["cmd"] as? String {
    case "speak": speak(command["segments"] as? [[String: Any]] ?? [], rate: command["rate"] as? Float ?? speechRateDefault)
    case "stop_speech": stopSpeechPlayback()
    case "mute_mic": setMicrophoneMuted(command["on"] as? Bool ?? false)
    case "stop": stopContinuation?.resume(); stopContinuation = nil
    default: emit(["error": "Bilinmeyen canlı ses komutu."])
    }
  }

  private func setMicrophoneMuted(_ muted: Bool) {
    if muted, voiceActivity.isCapturingSpeech { finishUtterance() }
    microphoneMuted = muted
    if muted {
      preRoll.removeAll(keepingCapacity: true)
      voiceActivity.finishCapture()
    }
  }

  private func watchCommands() {
    Thread.detachNewThread { [weak self] in
      while let line = readLine() {
        guard let data = line.data(using: .utf8),
          let command = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else { continue }
        Task { @MainActor [weak self] in self?.handleCommand(command) }
      }
      Task { @MainActor [weak self] in self?.stopContinuation?.resume(); self?.stopContinuation = nil }
    }
  }

  private func stopAudio() async {
    if voiceActivity.isCapturingSpeech { finishUtterance() }
    audioEngine.inputNode.removeTap(onBus: 0)
    speechPlayer.removeTap(onBus: 0)
    audioEngine.stop()
    stopSpeechPlayback()
    analyzerInput?.finish()
    analyzerInput = nil
    analyzerChannelConverter = nil
    if let analyzer {
      do { try await analyzer.finalizeAndFinishThroughEndOfInput() }
      catch { reportError("Apple konuşma tanıyıcısı kapatılamadı: \(error.localizedDescription)") }
      self.analyzer = nil
      await analyzerResults?.value
      analyzerResults = nil
      analyzerStart?.cancel()
      analyzerStart = nil
      emitAppleUtterances(appleUtteranceLedger.finishAll())
    }
    utteranceWriteQueue.sync {}
  }

  private func microphoneIsAuthorized() async -> Bool {
    switch AVCaptureDevice.authorizationStatus(for: .audio) {
    case .authorized: return true
    case .notDetermined:
      return await withCheckedContinuation { continuation in
        AVCaptureDevice.requestAccess(for: .audio) { continuation.resume(returning: $0) }
      }
    case .denied, .restricted: return false
    @unknown default: return false
    }
  }

  private func reportError(_ message: String) { emit(["error": message]) }
}

private struct LiveVoiceError: LocalizedError {
  let message: String
  init(_ message: String) { self.message = message }
  var errorDescription: String? { message }
}

private final class LiveAudioBufferBatch: @unchecked Sendable {
  let buffers: [AVAudioPCMBuffer]
  init(_ buffers: [AVAudioPCMBuffer]) { self.buffers = buffers }
}

private final class LiveUtteranceWriter: @unchecked Sendable {
  private let directory: URL
  private let format: AVAudioFormat
  private let converter: AVAudioConverter

  init(directory: URL, format: AVAudioFormat, converter: AVAudioConverter) {
    self.directory = directory
    self.format = format
    self.converter = converter
  }

  func write(_ buffers: [AVAudioPCMBuffer]) throws -> URL {
    let url = directory.appendingPathComponent("utterance-\(UUID().uuidString).wav")
    let file = try AVAudioFile(forWriting: url, settings: format.settings,
      commonFormat: .pcmFormatInt16, interleaved: true)
    for buffer in buffers {
      guard let converted = convert(buffer, with: converter, to: format) else {
        throw LiveVoiceError("Ses WAV biçimine dönüştürülemedi.")
      }
      try file.write(from: converted)
    }
    return url
  }
}

private let levelThrottleMic = LiveLevelEmissionThrottle()
private let levelThrottleSpeech = LiveLevelEmissionThrottle()

private final class LiveSpeechPlaybackMeter: @unchecked Sendable {
  private let lock = NSLock()
  private var isSpeaking = false
  private var lastPlaybackLevel: Float = 0
  private var speechEndedAtNanoseconds: UInt64 = 0

  func setSpeaking(_ speaking: Bool) {
    lock.lock()
    defer { lock.unlock() }
    guard isSpeaking != speaking else { return }
    isSpeaking = speaking
    if speaking {
      lastPlaybackLevel = 0
      speechEndedAtNanoseconds = 0
    } else {
      speechEndedAtNanoseconds = DispatchTime.now().uptimeNanoseconds
    }
  }

  func recordPlaybackLevel(_ level: Float) {
    lock.lock()
    defer { lock.unlock() }
    guard isSpeaking, level.isFinite else { return }
    lastPlaybackLevel = min(1, max(0, level))
  }

  func playbackLevelForEchoGuard() -> Float? {
    lock.lock()
    defer { lock.unlock() }
    let now = DispatchTime.now().uptimeNanoseconds
    let tailNanoseconds = UInt64(liveSpeechPlaybackEchoTailDuration * 1_000_000_000)
    let withinEchoTail = speechEndedAtNanoseconds > 0 && now >= speechEndedAtNanoseconds
      && now - speechEndedAtNanoseconds <= tailNanoseconds
    return isSpeaking || withinEchoTail ? lastPlaybackLevel : nil
  }
}

private final class LiveLevelEmissionThrottle: @unchecked Sendable {
  private let lock = NSLock()
  private var lastEmissionNanoseconds: UInt64 = 0

  func shouldEmit() -> Bool {
    lock.lock()
    defer { lock.unlock() }
    let now = DispatchTime.now().uptimeNanoseconds
    guard now &- lastEmissionNanoseconds >= 66_000_000 else { return false }
    lastEmissionNanoseconds = now
    return true
  }
}

private func decibels(for buffer: AVAudioPCMBuffer) -> Float {
  guard let rms = firstChannelRMS(for: buffer) else { return -120 }
  return rms > 0 ? 20 * log10(rms) : -120
}

private func normalizedLiveVoiceLevel(_ buffer: AVAudioPCMBuffer) -> Float {
  guard let rms = firstChannelRMS(for: buffer) else { return 0 }
  return min(1, max(0, rms * liveSpeechNormalizedLevelMultiplier))
}

private func liveSpeechDBFS(normalizedLevel: Float) -> Float {
  guard normalizedLevel.isFinite, normalizedLevel > 0 else { return -120 }
  return 20 * log10(normalizedLevel / liveSpeechNormalizedLevelMultiplier)
}

private func firstChannelRMS(for buffer: AVAudioPCMBuffer) -> Float? {
  guard let channels = buffer.floatChannelData, buffer.format.channelCount > 0 else { return nil }
  let frameCount = Int(buffer.frameLength)
  guard frameCount > 0 else { return nil }
  var sum: Float = 0
  for frame in 0..<frameCount {
    let sample = channels[0][frame]
    sum += sample * sample
  }
  return sqrt(sum / Float(frameCount))
}

private func liveSpeechPlayerFormat() -> AVAudioFormat? {
  AVAudioFormat(
    commonFormat: .pcmFormatFloat32,
    sampleRate: liveSpeechPlayerSampleRate,
    channels: 1,
    interleaved: false
  )
}
