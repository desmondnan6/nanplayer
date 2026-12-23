import AVFoundation
import CoreImage
import UIKit

private let resumeImageContext = CIContext()

func playbackVideoLayer() -> AVPlayerLayer? {
    func find(_ view: UIView) -> [AVPlayerLayer] {
        guard !view.isHidden else { return [] }
        if let layer = view.layer as? AVPlayerLayer, layer.player != nil {
            return [layer]
        }
        return view.subviews.flatMap(find)
    }
    guard let window = PluginHost.window else { return nil }
    let players = find(window)
    return players.count == 1 ? players.first : nil
}

func resumeVideoOutput(_ item: AVPlayerItem) -> AVPlayerItemVideoOutput {
    if let output = item.outputs.first(where: { $0 is AVPlayerItemVideoOutput }) as? AVPlayerItemVideoOutput {
        return output
    }
    let output = AVPlayerItemVideoOutput(pixelBufferAttributes: [
        kCVPixelBufferPixelFormatTypeKey as String: kCVPixelFormatType_32BGRA
    ])
    item.add(output)
    return output
}

func captureResumeVideoFrame(_ reply: @escaping PluginReply) {
    guard let player = playbackVideoLayer()?.player, let item = player.currentItem else {
        reply(.success(nil))
        return
    }
    let output = resumeVideoOutput(item)
    func capture(_ retry: Bool) {
        guard player.currentItem === item else {
            reply(.success(nil))
            return
        }
        let current = player.currentTime()
        var display = CMTime.invalid
        guard let buffer = output.copyPixelBuffer(forItemTime: current, itemTimeForDisplay: &display),
              !display.seconds.isFinite || abs(display.seconds - current.seconds) < 2 else {
            if retry {
                DispatchQueue.main.asyncAfter(deadline: .now() + .milliseconds(90)) { capture(false) }
            } else {
                reply(.success(nil))
            }
            return
        }
        DispatchQueue.global(qos: .userInitiated).async {
            let image = CIImage(cvPixelBuffer: buffer)
            let scale = min(1, 450 / max(image.extent.width, image.extent.height))
            let scaled = image.transformed(by: CGAffineTransform(scaleX: scale, y: scale))
            guard let cg = resumeImageContext.createCGImage(scaled, from: scaled.extent),
                  let jpeg = UIImage(cgImage: cg).jpegData(compressionQuality: 0.75) else {
                reply(.success(nil))
                return
            }
            reply(.success(jpeg.base64EncodedString()))
        }
    }
    capture(true)
}
