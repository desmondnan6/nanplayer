import UIKit

final class PlaybackControlsPlugin: NSObject, MyGoPlugin {
    private var revision = 0
    private var originalBrightness: CGFloat?
    private var pipRevision = 0
    private var pip: PlaybackPiP?

    func call(_ method: String, _ args: [String: Any], _ reply: @escaping PluginReply) {
        let screen = PluginHost.window?.windowScene?.screen ?? UIScreen.main
        let next = args["revision"] as? Int ?? 0
        switch method {
        case "pictureInPicture":
            guard next > pipRevision else {
                reply(.success(false))
                return
            }
            pipRevision = next
            pip?.stop()
            pip = nil
            if args["enabled"] as? Bool == true {
                pip = PlaybackPiP(revision: next, mpv: args["mpv"] as? Bool == true,
                                  live: args["live"] as? Bool == true)
                pip?.updateTime(position: args["position"] as? Double ?? 0, duration: args["duration"] as? Double ?? 0)
            }
            reply(.success(pip != nil))
            return
        case "prepareResumeFrame":
            if let player = playbackVideoLayer()?.player, let item = player.currentItem {
                _ = resumeVideoOutput(item)
            }
        case "resumeFrame":
            captureResumeVideoFrame(reply)
            return
        case "levels":
            reply(.success(["brightness": screen.brightness, "deviceVolume": false]))
            return
        case "brightness":
            if next > revision, let value = args["value"] as? Double {
                revision = next
                if originalBrightness == nil { originalBrightness = screen.brightness }
                screen.brightness = CGFloat(max(0.03, min(1, value)))
            }
        case "restoreBrightness":
            if next > revision {
                revision = next
                if let originalBrightness { screen.brightness = originalBrightness }
                originalBrightness = nil
            }
        default:
            reply(.failure(PluginFailure("NoMethod", method)))
            return
        }
        reply(.success(nil))
    }
}
