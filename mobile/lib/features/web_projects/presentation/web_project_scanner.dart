import 'package:flutter/material.dart';
import 'package:mobile_scanner/mobile_scanner.dart';

import '../../../core/l10n/l10n.dart';
import '../models/web_project.dart';

/// The camera returns a candidate only; it never opens a page or pairs a node.
class WebProjectScanner extends StatefulWidget {
  const WebProjectScanner({super.key});

  @override
  State<WebProjectScanner> createState() => _WebProjectScannerState();
}

class _WebProjectScannerState extends State<WebProjectScanner> {
  bool _finished = false;
  bool _invalidCode = false;

  void _detect(BarcodeCapture capture) {
    if (_finished ||
        !mounted ||
        ModalRoute.of(context)?.isCurrent != true ||
        Navigator.of(context).userGestureInProgress) {
      return;
    }
    for (final barcode in capture.barcodes) {
      if (barcode.format != BarcodeFormat.qrCode) continue;
      final uri = parseWebsiteLink(barcode.rawValue ?? '');
      if (uri == null) continue;
      _finished = true;
      Navigator.of(context).pop(uri);
      return;
    }
    if (capture.barcodes.isNotEmpty && !_invalidCode) {
      setState(() => _invalidCode = true);
    }
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    return Scaffold(
      appBar: AppBar(title: Text(l10n.webProjectsScan)),
      body: MobileScanner(
        onDetect: _detect,
        errorBuilder: (context, _) => Center(
          child: Padding(
            padding: const EdgeInsets.all(24),
            child: Text(
              l10n.webProjectsCameraUnavailable,
              textAlign: TextAlign.center,
            ),
          ),
        ),
      ),
      bottomNavigationBar: SafeArea(
        child: Padding(
          padding: const EdgeInsets.all(16),
          child: Text(
            _invalidCode
                ? l10n.webProjectsInvalidLink
                : l10n.webProjectsScanHint,
            textAlign: TextAlign.center,
          ),
        ),
      ),
    );
  }
}
