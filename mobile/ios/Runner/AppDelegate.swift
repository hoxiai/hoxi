import Flutter
import MobileCoreServices
import UIKit
import UniformTypeIdentifiers

@main
@objc class AppDelegate: FlutterAppDelegate {
  override func application(
    _ application: UIApplication,
    didFinishLaunchingWithOptions launchOptions: [UIApplication.LaunchOptionsKey: Any]?
  ) -> Bool {
    GeneratedPluginRegistrant.register(with: self)
    if let registrar = self.registrar(forPlugin: "HoxiFilesPlugin") {
      HoxiFilesPlugin.register(with: registrar)
    }
    return super.application(application, didFinishLaunchingWithOptions: launchOptions)
  }
}

/// Native iOS document picker and system share bridge for `hoxi.ai/files`.
final class HoxiFilesPlugin: NSObject, FlutterPlugin, UIDocumentPickerDelegate,
  UIAdaptivePresentationControllerDelegate
{
  private static let defaultMaxBytes = 15 * 1024 * 1024
  private var pendingPickResult: FlutterResult?
  private var pendingMaxBytes: Int = defaultMaxBytes
  private let ioQueue = DispatchQueue(label: "ai.hoxi.remote.files.io", qos: .userInitiated)

  static func register(with registrar: FlutterPluginRegistrar) {
    let channel = FlutterMethodChannel(
      name: "hoxi.ai/files",
      binaryMessenger: registrar.messenger()
    )
    let instance = HoxiFilesPlugin()
    registrar.addMethodCallDelegate(instance, channel: channel)
  }

  func handle(_ call: FlutterMethodCall, result: @escaping FlutterResult) {
    switch call.method {
    case "pickDocument":
      let args = call.arguments as? [String: Any]
      let requestedMax = (args?["maxBytes"] as? NSNumber)?.intValue ?? Self.defaultMaxBytes
      launchDocumentPicker(maxBytes: max(1, requestedMax), result: result)
    case "shareFile":
      let args = call.arguments as? [String: Any]
      let filename = (args?["filename"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines)
      let bytes = (args?["bytes"] as? FlutterStandardTypedData)?.data
      guard let filename, !filename.isEmpty, let bytes else {
        result(
          FlutterError(
            code: "invalid_args",
            message: "filename and bytes are required",
            details: nil
          )
        )
        return
      }
      shareFile(filename: filename, bytes: bytes, result: result)
    default:
      result(FlutterMethodNotImplemented)
    }
  }

  private func launchDocumentPicker(maxBytes: Int, result: @escaping FlutterResult) {
    finishPick(with: nil)
    guard let presenter = topViewController() else {
      result(
        FlutterError(
          code: "picker_unavailable",
          message: "document picker unavailable",
          details: nil
        )
      )
      return
    }
    pendingPickResult = result
    pendingMaxBytes = maxBytes
    let picker: UIDocumentPickerViewController
    if #available(iOS 14.0, *) {
      picker = UIDocumentPickerViewController(forOpeningContentTypes: [.item], asCopy: true)
    } else {
      picker = UIDocumentPickerViewController(
        documentTypes: [String(kUTTypeItem)],
        in: .import
      )
    }
    picker.delegate = self
    picker.allowsMultipleSelection = false
    picker.presentationController?.delegate = self
    presenter.present(picker, animated: true)
  }

  func documentPickerWasCancelled(_ controller: UIDocumentPickerViewController) {
    finishPick(with: nil)
  }

  func presentationControllerDidDismiss(_ presentationController: UIPresentationController) {
    finishPick(with: nil)
  }

  func documentPicker(
    _ controller: UIDocumentPickerViewController,
    didPickDocumentsAt urls: [URL]
  ) {
    guard let cb = pendingPickResult else { return }
    pendingPickResult = nil
    guard let url = urls.first else {
      cb(nil)
      return
    }
    let maxBytes = pendingMaxBytes
    ioQueue.async {
      let accessed = url.startAccessingSecurityScopedResource()
      defer {
        if accessed {
          url.stopAccessingSecurityScopedResource()
        }
      }
      do {
        if let values = try? url.resourceValues(forKeys: [.fileSizeKey]),
          let size = values.fileSize,
          size > maxBytes
        {
          DispatchQueue.main.async {
            cb(
              FlutterError(
                code: "file_too_large",
                message: "File exceeds limit",
                details: size
              )
            )
          }
          return
        }
        guard let data = try Self.readBounded(url: url, maxBytes: maxBytes) else {
          DispatchQueue.main.async {
            cb(
              FlutterError(
                code: "file_too_large",
                message: "File exceeds limit",
                details: maxBytes + 1
              )
            )
          }
          return
        }
        let rawName = url.lastPathComponent.trimmingCharacters(in: .whitespacesAndNewlines)
        let displayName = rawName.isEmpty ? "document" : rawName
        let mime = Self.resolveMimeType(for: url)
        DispatchQueue.main.async {
          cb([
            "name": displayName,
            "mime": mime,
            "bytes": FlutterStandardTypedData(bytes: data),
          ])
        }
      } catch {
        DispatchQueue.main.async {
          cb(
            FlutterError(
              code: "read_failed",
              message: error.localizedDescription,
              details: nil
            )
          )
        }
      }
    }
  }

  private func shareFile(
    filename: String,
    bytes: Data,
    result: @escaping FlutterResult
  ) {
    let safeName = Self.sanitizeFilename(filename)
    ioQueue.async {
      do {
        let fm = FileManager.default
        let root = fm.temporaryDirectory.appendingPathComponent("hoxi_share", isDirectory: true)
        let itemDir = root.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try fm.createDirectory(at: itemDir, withIntermediateDirectories: true)
        let cutoff = Date().addingTimeInterval(-3600)
        if let children = try? fm.contentsOfDirectory(
          at: root,
          includingPropertiesForKeys: [.contentModificationDateKey],
          options: [.skipsHiddenFiles]
        ) {
          for child in children where child != itemDir {
            let modified = (try? child.resourceValues(forKeys: [.contentModificationDateKey]))?
              .contentModificationDate
            if let modified, modified < cutoff {
              try? fm.removeItem(at: child)
            }
          }
        }
        let fileURL = itemDir.appendingPathComponent(safeName)
        try bytes.write(to: fileURL, options: [.atomic])
        DispatchQueue.main.async { [weak self] in
          guard let presenter = self?.topViewController() else {
            result(
              FlutterError(
                code: "share_failed",
                message: "unable to share file",
                details: nil
              )
            )
            return
          }
          let activityVC = UIActivityViewController(
            activityItems: [fileURL],
            applicationActivities: nil
          )
          if let popover = activityVC.popoverPresentationController {
            popover.sourceView = presenter.view
            popover.sourceRect = CGRect(
              x: presenter.view.bounds.midX,
              y: presenter.view.bounds.midY,
              width: 1,
              height: 1
            )
            popover.permittedArrowDirections = []
          }
          presenter.present(activityVC, animated: true)
          result(true)
        }
      } catch {
        DispatchQueue.main.async {
          result(
            FlutterError(
              code: "write_failed",
              message: error.localizedDescription,
              details: nil
            )
          )
        }
      }
    }
  }

  private func finishPick(with value: Any?) {
    guard let cb = pendingPickResult else { return }
    pendingPickResult = nil
    cb(value)
  }

  private func topViewController() -> UIViewController? {
    let windowScenes = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }
    let activeScene =
      windowScenes.first(where: { $0.activationState == .foregroundActive })
      ?? windowScenes.first
    let root =
      activeScene?.windows.first(where: { $0.isKeyWindow })?.rootViewController
      ?? activeScene?.windows.first?.rootViewController
      ?? UIApplication.shared.delegate?.window??.rootViewController
    var top = root
    while let presented = top?.presentedViewController {
      top = presented
    }
    return top
  }

  private static func readBounded(url: URL, maxBytes: Int) throws -> Data? {
    guard let stream = InputStream(url: url) else {
      throw NSError(
        domain: "HoxiFilesPlugin",
        code: 1,
        userInfo: [NSLocalizedDescriptionKey: "Unable to open selected document"]
      )
    }
    stream.open()
    defer { stream.close() }

    var result = Data()
    let chunkSize = 16 * 1024
    var buffer = [UInt8](repeating: 0, count: chunkSize)
    while true {
      let read = stream.read(&buffer, maxLength: chunkSize)
      if read < 0 {
        throw stream.streamError
          ?? NSError(
            domain: "HoxiFilesPlugin",
            code: 2,
            userInfo: [NSLocalizedDescriptionKey: "Failed to read document"]
          )
      }
      if read == 0 { break }
      if result.count + read > maxBytes {
        return nil
      }
      result.append(buffer, count: read)
    }
    return result
  }

  private static func resolveMimeType(for url: URL) -> String {
    let ext = url.pathExtension.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
    if !ext.isEmpty {
      if #available(iOS 14.0, *) {
        if let mime = UTType(filenameExtension: ext)?.preferredMIMEType, !mime.isEmpty {
          return mime
        }
      } else if let uti = UTTypeCreatePreferredIdentifierForTag(
        kUTTagClassFilenameExtension,
        ext as CFString,
        nil
      )?.takeRetainedValue(),
        let mime = UTTypeCopyPreferredTagWithClass(
          uti,
          kUTTagClassMIMEType
        )?.takeRetainedValue() as String?,
        !mime.isEmpty
      {
        return mime
      }
    }
    return "application/octet-stream"
  }

  private static func sanitizeFilename(_ raw: String) -> String {
    var base = raw
    if let idx = base.lastIndex(of: "/") {
      base = String(base[base.index(after: idx)...])
    }
    if let idx = base.lastIndex(of: "\\") {
      base = String(base[base.index(after: idx)...])
    }
    let cleaned =
      base
      .replacingOccurrences(of: "\r", with: "_")
      .replacingOccurrences(of: "\n", with: "_")
      .replacingOccurrences(of: "\t", with: "_")
      .trimmingCharacters(in: .whitespacesAndNewlines)
    if cleaned.isEmpty || cleaned == "." || cleaned == ".." {
      return "file.bin"
    }
    return cleaned
  }
}
