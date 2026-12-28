import CoreMedia
import LiveKitWebRTC
import VideoToolbox

/// Adds 10-bit HEVC to the library's decoders, whose own HEVC decoder always
/// asks VideoToolbox for 8-bit pictures.
final class DecoderFactory: NSObject, LKRTCVideoDecoderFactory {
    private let base = LKRTCDefaultVideoDecoderFactory()

    func supportedCodecs() -> [LKRTCVideoCodecInfo] {
        guard VTIsHardwareDecodeSupported(kCMVideoCodecType_HEVC) else { return base.supportedCodecs() }
        return [LKRTCVideoCodecInfo(name: "H265", parameters: ["profile-id": "2"])] + base.supportedCodecs()
    }

    func createDecoder(_ info: LKRTCVideoCodecInfo) -> LKRTCVideoDecoder? {
        info.name == "H265" && info.parameters["profile-id"] == "2" ? TenBitDecoder() : base.createDecoder(info)
    }
}

/// Passes HEVC Main 10 frames to VideoToolbox. The host never reorders
/// frames, so pictures come out in the order they went in.
final class TenBitDecoder: NSObject, LKRTCVideoDecoder {
    private var callback: RTCVideoDecoderCallback?
    private var format: CMVideoFormatDescription?
    private var session: VTDecompressionSession?
    private let lock = NSLock()
    private var failed = false // in a VideoToolbox callback

    func setCallback(_ callback: @escaping RTCVideoDecoderCallback) { self.callback = callback }
    func startDecode(withNumberOfCores numberOfCores: Int32) -> Int { 0 }
    func implementationName() -> String { "VideoToolbox 10-bit" }

    func release() -> Int {
        close()
        callback = nil
        return 0
    }

    private func close() {
        if let session {
            VTDecompressionSessionWaitForAsynchronousFrames(session)
            VTDecompressionSessionInvalidate(session)
        }
        session = nil
        format = nil
    }

    /// Any error makes WebRTC ask the host for a keyframe.
    func decode(_ image: LKRTCEncodedImage, missingFrames: Bool, codecSpecificInfo info: LKRTCCodecSpecificInfo?,
                renderTimeMs: Int64) -> Int {
        lock.lock()
        let retry = failed
        failed = false
        lock.unlock()
        let units = Self.units(image.buffer)
        guard !retry, let callback, open(units), let format, let session,
              let sample = Self.sample(units, format) else { return -1 }
        let stamp = image.timeStamp
        let status = VTDecompressionSessionDecodeFrame(session, sampleBuffer: sample, flags: ._EnableAsynchronousDecompression,
                                                       infoFlagsOut: nil) { [weak self] status, _, picture, _, _ in
            guard status == noErr, let picture else {
                self?.lock.lock()
                self?.failed = true
                self?.lock.unlock()
                return
            }
            // Preserve PQ, Rec.2020 and mastering metadata supplied by VideoToolbox.
            let transfer = CVBufferCopyAttachment(picture, kCVImageBufferTransferFunctionKey, nil)
            if transfer as? String != kCVImageBufferTransferFunction_SMPTE_ST_2084_PQ as String {
                // Label colors like the library's decoder, so both depths look alike.
                CVBufferRemoveAttachment(picture, kCVImageBufferCGColorSpaceKey)
                for (key, value) in [(kCVImageBufferColorPrimariesKey, kCVImageBufferColorPrimaries_ITU_R_709_2),
                                     (kCVImageBufferTransferFunctionKey, kCVImageBufferTransferFunction_sRGB),
                                     (kCVImageBufferYCbCrMatrixKey, kCVImageBufferYCbCrMatrix_ITU_R_709_2)] {
                    CVBufferSetAttachment(picture, key, value, .shouldPropagate)
                }
            }
            let frame = LKRTCVideoFrame(buffer: LKRTCCVPixelBuffer(pixelBuffer: picture), rotation: ._0, timeStampNs: 0)
            frame.timeStamp = Int32(bitPattern: stamp)
            callback(frame)
        }
        if status != noErr { close() } // such as after the app was in the background
        return status == noErr ? 0 : -1
    }

    /// Keyframes carry the parameter sets. Reports whether there's a session.
    private func open(_ units: [Data]) -> Bool {
        let sets = units.filter { (32...34).contains($0[$0.startIndex] >> 1 & 63) }
        guard !sets.isEmpty else { return session != nil }
        var next: CMVideoFormatDescription?
        let bytes = sets.map { $0 as NSData }
        CMVideoFormatDescriptionCreateFromHEVCParameterSets(
            allocator: nil, parameterSetCount: sets.count,
            parameterSetPointers: bytes.map { $0.bytes.assumingMemoryBound(to: UInt8.self) },
            parameterSetSizes: bytes.map(\.length), nalUnitHeaderLength: 4, extensions: nil, formatDescriptionOut: &next)
        guard let next else { return false }
        if session != nil, let format, CMFormatDescriptionEqual(format, otherFormatDescription: next) { return true }
        close()
        let pixels: [CFString: Any] = [kCVPixelBufferPixelFormatTypeKey: kCVPixelFormatType_420YpCbCr10BiPlanarVideoRange,
                                       kCVPixelBufferIOSurfacePropertiesKey: [:] as CFDictionary]
        VTDecompressionSessionCreate(allocator: nil, formatDescription: next, decoderSpecification: nil,
                                     imageBufferAttributes: pixels as CFDictionary, outputCallback: nil,
                                     decompressionSessionOut: &session)
        guard let session else { return false }
        VTSessionSetProperty(session, key: kVTDecompressionPropertyKey_RealTime, value: kCFBooleanTrue)
        format = next
        return true
    }

    /// Splits an Annex B frame at its start codes.
    private static func units(_ data: Data) -> [Data] {
        let code = Data([0, 0, 1])
        var list = [Data](), start: Int?, at = data.startIndex
        while let next = data.range(of: code, in: at..<data.endIndex) {
            if let start { list.append(trim(data[start..<next.lowerBound])) }
            start = next.upperBound
            at = next.upperBound
        }
        if let start { list.append(trim(data[start...])) }
        return list.filter { $0.count > 2 }
    }

    /// Zeros before a four-byte start code belong to neither unit.
    private static func trim(_ unit: Data) -> Data {
        unit.prefix(upTo: unit.lastIndex { $0 != 0 }.map { $0 + 1 } ?? unit.startIndex)
    }

    private static func sample(_ units: [Data], _ format: CMVideoFormatDescription) -> CMSampleBuffer? {
        var data = Data()
        for unit in units {
            withUnsafeBytes(of: UInt32(unit.count).bigEndian) { data.append(contentsOf: $0) }
            data.append(unit)
        }
        var block: CMBlockBuffer?
        CMBlockBufferCreateWithMemoryBlock(allocator: nil, memoryBlock: nil, blockLength: data.count, blockAllocator: nil,
                                           customBlockSource: nil, offsetToData: 0, dataLength: data.count,
                                           flags: kCMBlockBufferAssureMemoryNowFlag, blockBufferOut: &block)
        guard let block, data.withUnsafeBytes({
            CMBlockBufferReplaceDataBytes(with: $0.baseAddress!, blockBuffer: block, offsetIntoDestination: 0, dataLength: data.count)
        }) == noErr else { return nil }
        var sample: CMSampleBuffer?
        CMSampleBufferCreateReady(allocator: nil, dataBuffer: block, formatDescription: format, sampleCount: 1,
                                  sampleTimingEntryCount: 0, sampleTimingArray: nil, sampleSizeEntryCount: 0,
                                  sampleSizeArray: nil, sampleBufferOut: &sample)
        return sample
    }
}
