import Foundation
import Vision
import PDFKit
import ImageIO

// Local only, bounded work per attachment. Input and output are pipes.
let input = FileHandle.standardInput.readDataToEndOfFile()
if CommandLine.arguments.dropFirst().first == "application/pdf" {
    guard let pdf = PDFDocument(data: input), !pdf.isLocked else { exit(2) }
    for index in 0..<min(500, pdf.pageCount) {
        if let text = pdf.page(at: index)?.string { print(text) }
    }
} else {
    guard let src = CGImageSourceCreateWithData(input as CFData,nil),
          let image = CGImageSourceCreateThumbnailAtIndex(src,0,[
            kCGImageSourceCreateThumbnailFromImageAlways: true,
            kCGImageSourceCreateThumbnailWithTransform: true,
            kCGImageSourceThumbnailMaxPixelSize: 3200
          ] as CFDictionary) else { exit(2) }
    let request = VNRecognizeTextRequest()
    request.recognitionLevel = .accurate
    request.recognitionLanguages = ["zh-Hans","en-US"]
    request.usesLanguageCorrection = true
    try VNImageRequestHandler(cgImage: image).perform([request])
    for line in request.results ?? [] {
        if let value = line.topCandidates(1).first?.string { print(value) }
    }
}
