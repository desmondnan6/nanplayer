import Accelerate
import AVKit
import UIKit

// AVKit finds the active UIWindowScene through the layer's owning view.
// A bare sublayer can report PiP as possible but fail to start on iPhone.
private final class PiPSampleView: UIView {
    override class var layerClass: AnyClass { AVSampleBufferDisplayLayer.self }
    var displayLayer: AVSampleBufferDisplayLayer { layer as! AVSampleBufferDisplayLayer }
}

// Only the system fallback has an AVPlayerLayer. For libmpv, AVKit consumes
// a sample layer behind the app's content, fed from the same playing video.
final class PlaybackPiP: NSObject, AVPictureInPictureControllerDelegate, AVPictureInPictureSampleBufferPlaybackDelegate {
    static weak var current: PlaybackPiP?
    let revision: Int
    private var controller: AVPictureInPictureController!
    private var sampleView: PiPSampleView?
    private var paused = false
    private var playbackRange: CMTimeRange = .invalid

    init?(revision: Int, mpv: Bool, live: Bool) {
        guard AVPictureInPictureController.isPictureInPictureSupported() else { return nil }
        self.revision = revision
        super.init()
        if mpv {
            if live { playbackRange = CMTimeRange(start: .zero, duration: .positiveInfinity) }
            guard let window = PluginHost.window else { return nil }
            let view = PiPSampleView(frame: window.bounds)
            view.autoresizingMask = [.flexibleWidth, .flexibleHeight]
            view.isUserInteractionEnabled = false
            window.insertSubview(view, at: 0)
            sampleView = view
            let source = AVPictureInPictureController.ContentSource(sampleBufferDisplayLayer: view.displayLayer, playbackDelegate: self)
            controller = AVPictureInPictureController(contentSource: source)
            controller.requiresLinearPlayback = true
        } else {
            guard let layer = playbackVideoLayer(), let pip = AVPictureInPictureController(playerLayer: layer) else { return nil }
            controller = pip
        }
        controller.delegate = self
        controller.canStartPictureInPictureAutomaticallyFromInline = true
        NotificationCenter.default.addObserver(self, selector: #selector(returnToPlayer),
            name: UIApplication.didBecomeActiveNotification, object: nil)
        PlaybackPiP.current = self
    }

    // Reopening from the app icon bypasses AVKit's restore button.
    @objc private func returnToPlayer(_ notification: Notification) {
        if controller.isPictureInPictureActive { controller.stopPictureInPicture() }
    }

    func stop() {
        NotificationCenter.default.removeObserver(self)
        controller.delegate = nil
        controller.canStartPictureInPictureAutomaticallyFromInline = false
        controller.stopPictureInPicture()
        controller.contentSource = nil
        sampleView?.removeFromSuperview()
        PlaybackPiP.current = nil
    }

    func display(_ sample: CMSampleBuffer) {
        guard let renderer = sampleView?.displayLayer.sampleBufferRenderer else { return }
        if renderer.requiresFlushToResumeDecoding { renderer.flush() }
        if renderer.isReadyForMoreMediaData { renderer.enqueue(sample) }
    }

    func updateTime(position: Double, duration: Double) {
        guard sampleView != nil, !playbackRange.duration.isPositiveInfinity,
              duration > 0, duration.isFinite, position.isFinite else { return }
        // Samples use the host clock. Map the episode's start onto that same clock.
        let now = CMClockGetTime(CMClockGetHostTimeClock())
        let offset = CMTime(seconds: min(max(position, 0), duration), preferredTimescale: 1000)
        let length = CMTime(seconds: duration, preferredTimescale: 1000)
        let start = now - offset
        if playbackRange.duration == length, playbackRange.containsTime(now),
           abs((playbackRange.start - start).seconds) < 0.5 { return }
        playbackRange = CMTimeRange(start: start, duration: length)
        controller.invalidatePlaybackState()
    }

    private func notify(_ active: Bool) {
        PluginHost.emit("playbackcontrols", "pictureInPicture", ["revision": revision, "active": active] as [String: Any])
    }

    func pictureInPictureControllerWillStartPictureInPicture(_ c: AVPictureInPictureController) {
        notify(true)
    }

    func pictureInPictureController(_ c: AVPictureInPictureController, failedToStartPictureInPictureWithError error: Error) {
        notify(false)
    }

    func pictureInPictureControllerDidStopPictureInPicture(_ c: AVPictureInPictureController) {
        notify(false)
    }

    func pictureInPictureController(_ c: AVPictureInPictureController,
                                    restoreUserInterfaceForPictureInPictureStopWithCompletionHandler done: @escaping (Bool) -> Void) {
        done(true) // The player page stays mounted.
    }

    func pictureInPictureController(_ c: AVPictureInPictureController, setPlaying playing: Bool) {
        paused = !playing
        c.invalidatePlaybackState()
        PluginHost.emit("playbackcontrols", "pictureInPicture", ["revision": revision, "playing": playing] as [String: Any])
    }

    func pictureInPictureControllerIsPlaybackPaused(_ c: AVPictureInPictureController) -> Bool { paused }
    func pictureInPictureControllerTimeRangeForPlayback(_ c: AVPictureInPictureController) -> CMTimeRange {
        playbackRange
    }
    func pictureInPictureController(_ c: AVPictureInPictureController, didTransitionToRenderSize size: CMVideoDimensions) {}
    func pictureInPictureController(_ c: AVPictureInPictureController, skipByInterval interval: CMTime, completion: @escaping () -> Void) {
        completion()
    }
}

@_cdecl("xiaomu_pip_time")
public func xiaomuPiPTime(_ revision: UInt64, _ position: Double, _ duration: Double) {
    DispatchQueue.main.async {
        guard let pip = PlaybackPiP.current, pip.revision == revision else { return }
        pip.updateTime(position: position, duration: duration)
    }
}

// At most one sample waiting on the main queue. Never retain Go memory
// beyond this call, and never wait on the main thread from an mpv worker.
private let frameSlot = DispatchSemaphore(value: 1)

@_cdecl("xiaomu_pip_frame")
public func xiaomuPiPFrame(_ revision: UInt64, _ pixels: UnsafeRawPointer, _ w: Int32, _ h: Int32, _ stride: Int32) -> Int32 {
    guard frameSlot.wait(timeout: .now()) == .success else { return 1 }
    guard let sample = makePiPSample(pixels, Int(w), Int(h), Int(stride)) else {
        frameSlot.signal()
        return 0
    }
    DispatchQueue.main.async {
        defer { frameSlot.signal() }
        if let pip = PlaybackPiP.current, pip.revision == revision { pip.display(sample) }
    }
    return 1
}

private func makePiPSample(_ pixels: UnsafeRawPointer, _ w: Int, _ h: Int, _ stride: Int) -> CMSampleBuffer? {
    var buffer: CVPixelBuffer?
    let attrs = [kCVPixelBufferIOSurfacePropertiesKey: [:]] as CFDictionary
    guard CVPixelBufferCreate(nil, w, h, kCVPixelFormatType_32BGRA, attrs, &buffer) == kCVReturnSuccess,
          let buffer, CVPixelBufferLockBaseAddress(buffer, []) == kCVReturnSuccess else { return nil }
    var src = vImage_Buffer(data: UnsafeMutableRawPointer(mutating: pixels), height: UInt(h), width: UInt(w), rowBytes: stride)
    var dst = vImage_Buffer(data: CVPixelBufferGetBaseAddress(buffer), height: UInt(h), width: UInt(w), rowBytes: CVPixelBufferGetBytesPerRow(buffer))
    let status = vImagePermuteChannels_ARGB8888(&src, &dst, [2, 1, 0, 3], 0)
    CVPixelBufferUnlockBaseAddress(buffer, [])
    var format: CMVideoFormatDescription?
    guard status == kvImageNoError, CMVideoFormatDescriptionCreateForImageBuffer(allocator: nil, imageBuffer: buffer,
            formatDescriptionOut: &format) == noErr, let format else { return nil }
    var timing = CMSampleTimingInfo(duration: .invalid, presentationTimeStamp: CMClockGetTime(CMClockGetHostTimeClock()), decodeTimeStamp: .invalid)
    var sample: CMSampleBuffer?
    guard CMSampleBufferCreateReadyWithImageBuffer(allocator: nil, imageBuffer: buffer, formatDescription: format,
            sampleTiming: &timing, sampleBufferOut: &sample) == noErr else { return nil }
    return sample
}
