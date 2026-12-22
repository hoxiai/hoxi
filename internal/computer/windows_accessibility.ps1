$ErrorActionPreference = 'Stop'
[Console]::InputEncoding = New-Object System.Text.UTF8Encoding($false)
[Console]::OutputEncoding = New-Object System.Text.UTF8Encoding($false)

Add-Type -AssemblyName UIAutomationClient
Add-Type -AssemblyName UIAutomationTypes
Add-Type -AssemblyName System.Drawing

Add-Type -ReferencedAssemblies UIAutomationClient,UIAutomationTypes,System.Drawing,WindowsBase -TypeDefinition @'
using System;
using System.Collections.Generic;
using System.Drawing;
using System.Drawing.Imaging;
using System.IO;
using System.Runtime.InteropServices;
using System.Windows;
using System.Windows.Automation;

public static class HoxiDesktopWorker {
  [StructLayout(LayoutKind.Sequential)] public struct Rect { public int Left, Top, Right, Bottom; }
  [DllImport("user32.dll")] public static extern bool PrintWindow(IntPtr window, IntPtr dc, uint flags);
  [DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr window, out Rect rect);
  [DllImport("user32.dll")] public static extern IntPtr SetThreadDpiAwarenessContext(IntPtr context);
  [DllImport("user32.dll")] public static extern IntPtr GetForegroundWindow();

  private static readonly HashSet<string> InteractiveTypes = new HashSet<string> {
    "ControlType.Button", "ControlType.Edit", "ControlType.ComboBox", "ControlType.CheckBox",
    "ControlType.RadioButton", "ControlType.MenuItem", "ControlType.TabItem", "ControlType.Hyperlink",
    "ControlType.ListItem", "ControlType.Slider", "ControlType.SplitButton", "ControlType.TreeItem"
  };

  private static readonly HashSet<string> ContainerTypes = new HashSet<string> {
    "ControlType.Window", "ControlType.Pane", "ControlType.Group", "ControlType.Custom",
    "ControlType.Document", "ControlType.ScrollBar", "ControlType.List", "ControlType.Table",
    "ControlType.Tree", "ControlType.ToolBar", "ControlType.Tab", "ControlType.DataGrid",
    "ControlType.TitleBar", "ControlType.MenuBar"
  };

  private static ImageCodecInfo GetJpegEncoder() {
    foreach (var codec in ImageCodecInfo.GetImageEncoders()) {
      if (codec.FormatID == ImageFormat.Jpeg.Guid) return codec;
    }
    return null;
  }

  private static bool IsMostlyBlack(Bitmap bmp) {
    int w = bmp.Width, h = bmp.Height;
    if (w < 8 || h < 8) return false;
    int nonBlack = 0;
    for (int gy = 1; gy <= 5; gy++) {
      int y = (h * gy) / 6;
      for (int gx = 1; gx <= 5; gx++) {
        int x = (w * gx) / 6;
        Color c = bmp.GetPixel(x, y);
        if (c.R > 4 || c.G > 4 || c.B > 4) {
          nonBlack++;
          if (nonBlack >= 2) return false;
        }
      }
    }
    return true;
  }

  public static Dictionary<string, object> CaptureWindow(long hwndVal) {
    return CaptureWindowRegion(hwndVal, false, 0, 0, 0, 0);
  }

  public static Dictionary<string, object> CaptureWindowRegion(long hwndVal, bool hasRegion, double rx, double ry, double rw, double rh) {
    IntPtr prevDpi = SetThreadDpiAwarenessContext((IntPtr)(-4));
    try {
      IntPtr hwnd = (IntPtr)hwndVal;
      Rect bounds;
      if (!GetWindowRect(hwnd, out bounds)) throw new Exception("window_closed");
      int width = bounds.Right - bounds.Left;
      int height = bounds.Bottom - bounds.Top;
      if (width < 1 || height < 1 || (long)width * height > 16000000L) throw new Exception("capture_exceeds_budget");
      using (var bitmap = new Bitmap(width, height))
      using (var graphics = Graphics.FromImage(bitmap)) {
        IntPtr dc = graphics.GetHdc();
        bool ok;
        try { ok = PrintWindow(hwnd, dc, 2); }
        finally { graphics.ReleaseHdc(dc); }
        if (!ok || (IsMostlyBlack(bitmap) && GetForegroundWindow() == hwnd)) {
          if (GetForegroundWindow() == hwnd) {
            try {
              graphics.CopyFromScreen(bounds.Left, bounds.Top, 0, 0, new System.Drawing.Size(width, height), CopyPixelOperation.SourceCopy);
              ok = true;
            } catch { }
          }
        }
        if (!ok) throw new Exception("window_capture_unavailable");
        Bitmap src = bitmap;
        Bitmap cropped = null;
        try {
          if (hasRegion && rw >= 4 && rh >= 4) {
            int cx0 = Math.Max(0, Math.Min(width - 1, (int)Math.Floor(rx)));
            int cy0 = Math.Max(0, Math.Min(height - 1, (int)Math.Floor(ry)));
            int cx1 = Math.Max(cx0 + 1, Math.Min(width, (int)Math.Ceiling(rx + rw)));
            int cy1 = Math.Max(cy0 + 1, Math.Min(height, (int)Math.Ceiling(ry + rh)));
            cropped = bitmap.Clone(new Rectangle(cx0, cy0, cx1 - cx0, cy1 - cy0), bitmap.PixelFormat);
            src = cropped;
          }
          double scale = Math.Min(1.0, 1600.0 / Math.Max(src.Width, src.Height));
          int outW = Math.Max(1, (int)(src.Width * scale));
          int outH = Math.Max(1, (int)(src.Height * scale));
          using (var small = (outW == src.Width && outH == src.Height) ? (Bitmap)src.Clone() : new Bitmap(src, outW, outH))
          using (var stream = new MemoryStream()) {
            var codec = GetJpegEncoder();
            if (codec != null) {
              var ep = new EncoderParameters(1);
              ep.Param[0] = new EncoderParameter(System.Drawing.Imaging.Encoder.Quality, 86L);
              small.Save(stream, codec, ep);
            } else {
              small.Save(stream, ImageFormat.Jpeg);
            }
            return new Dictionary<string, object> {
              { "image", Convert.ToBase64String(stream.ToArray()) },
              { "width", small.Width },
              { "height", small.Height }
            };
          }
        } finally {
          if (cropped != null) cropped.Dispose();
        }
      }
    } finally {
      if (prevDpi != IntPtr.Zero) SetThreadDpiAwarenessContext(prevDpi);
    }
  }

  private static CacheRequest BuildCacheRequest() {
    var cr = new CacheRequest();
    cr.TreeScope = TreeScope.Element | TreeScope.Children;
    cr.TreeFilter = Automation.ControlViewCondition;
    cr.Add(AutomationElement.ControlTypeProperty);
    cr.Add(AutomationElement.NameProperty);
    cr.Add(AutomationElement.ProcessIdProperty);
    cr.Add(AutomationElement.IsPasswordProperty);
    cr.Add(AutomationElement.IsEnabledProperty);
    cr.Add(AutomationElement.HasKeyboardFocusProperty);
    cr.Add(AutomationElement.IsOffscreenProperty);
    cr.Add(AutomationElement.BoundingRectangleProperty);
    cr.Add(AutomationElement.RuntimeIdProperty);
    cr.Add(ValuePattern.Pattern);
    cr.Add(ValuePattern.ValueProperty);
    cr.Add(TogglePattern.Pattern);
    cr.Add(TogglePattern.ToggleStateProperty);
    cr.Add(SelectionItemPattern.Pattern);
    cr.Add(SelectionItemPattern.IsSelectedProperty);
    cr.Add(ExpandCollapsePattern.Pattern);
    cr.Add(ExpandCollapsePattern.ExpandCollapseStateProperty);
    return cr;
  }

  public static Dictionary<string, object> InspectWindow(long hwndVal, int expectedPid, bool capture) {
    IntPtr prevDpi = SetThreadDpiAwarenessContext((IntPtr)(-4));
    try {
      var cr = BuildCacheRequest();
      AutomationElement root;
      using (cr.Activate()) {
        root = AutomationElement.FromHandle((IntPtr)hwndVal);
      }
      if (root == null || root.Cached.ProcessId != expectedPid) throw new Exception("target_app_changed");

      var winRect = root.Cached.BoundingRectangle;
      var interactive = new List<Dictionary<string, object>>();
      var content = new List<Dictionary<string, object>>();
      int visited = 0;
      const int maxVisited = 4000;
      bool complete = true;
      long deadlineTicks = DateTime.UtcNow.AddMilliseconds(1800).Ticks;

      Action<AutomationElement, int> walk = null;
      walk = (el, depth) => {
        if (el == null) return;
        if (depth > 32 || visited >= maxVisited || DateTime.UtcNow.Ticks >= deadlineTicks) {
          complete = false;
          return;
        }
        visited++;
        try {
          var c = el.Cached;
          if (c.ProcessId != expectedPid) return;
          string role = c.ControlType != null ? c.ControlType.ProgrammaticName : "";
          if (role == "ControlType.ScrollBar") return;
          bool secure = c.IsPassword;
          bool isInter = secure || InteractiveTypes.Contains(role);
          string name = "";
          string val = "";
          object checkedObj = null;
          object selectedObj = null;
          object expandedObj = null;

          if (!secure) {
            name = c.Name ?? "";
            if (name.Length > 256) name = name.Substring(0, 256);
            object pat;
            if (el.TryGetCachedPattern(ValuePattern.Pattern, out pat) && pat != null) {
              var vp = (ValuePattern)pat;
              val = vp.Cached.Value ?? "";
              if (val.Length > 1000) val = val.Substring(0, 496) + " [...] " + val.Substring(val.Length - 497);
            }
            if (name.Length > 0 && val.Length > 0 && name == val) val = "";
            if (el.TryGetCachedPattern(TogglePattern.Pattern, out pat) && pat != null) {
              checkedObj = (((TogglePattern)pat).Cached.ToggleState == ToggleState.On);
            }
            if (el.TryGetCachedPattern(SelectionItemPattern.Pattern, out pat) && pat != null) {
              selectedObj = ((SelectionItemPattern)pat).Cached.IsSelected;
            }
            if (el.TryGetCachedPattern(ExpandCollapsePattern.Pattern, out pat) && pat != null) {
              var st = ((ExpandCollapsePattern)pat).Cached.ExpandCollapseState;
              if (st == ExpandCollapseState.Expanded || st == ExpandCollapseState.PartiallyExpanded) expandedObj = true;
              else if (st == ExpandCollapseState.Collapsed) expandedObj = false;
            }
          }

          var b = c.BoundingRectangle;
          bool hasSize = !b.IsEmpty && b.Width > 0.5 && b.Height > 0.5;
          bool visible = hasSize && !c.IsOffscreen && (winRect.IsEmpty ||
            (b.Left < winRect.Right && b.Right > winRect.Left && b.Top < winRect.Bottom && b.Bottom > winRect.Top));
          bool thinNameless = isInter && !secure && name.Length == 0 && val.Length == 0 && (b.Width <= 12 || b.Height <= 12);
          bool shouldEmit = secure || (isInter && visible && !thinNameless) ||
            (!ContainerTypes.Contains(role) && visible && (name.Length > 0 || val.Length > 0)) ||
            (visible && name.Length > 0 && val.Length > 0);

          if (shouldEmit) {
            var entry = new Dictionary<string, object> {
              { "role", role },
              { "name", name },
              { "value", val },
              { "secure", secure },
              { "depth", depth },
              { "bounds", new Dictionary<string, object> {
                { "x", hasSize ? b.X : 0.0 },
                { "y", hasSize ? b.Y : 0.0 },
                { "width", hasSize ? b.Width : 0.0 },
                { "height", hasSize ? b.Height : 0.0 }
              } }
            };
            if (!secure) {
              try {
                var ridObj = el.GetCachedPropertyValue(AutomationElement.RuntimeIdProperty);
                var rid = ridObj as int[];
                if (rid != null && rid.Length > 0) entry["nativeID"] = string.Join(".", rid);
              } catch { }
            }
            if (c.HasKeyboardFocus) entry["focused"] = true;
            if (isInter && !c.IsEnabled) entry["disabled"] = true;
            if (checkedObj != null) entry["checked"] = checkedObj;
            if (selectedObj != null) entry["selected"] = selectedObj;
            if (expandedObj != null) entry["expanded"] = expandedObj;
            if (isInter) interactive.Add(entry);
            else if (content.Count < 900) content.Add(entry);
            else complete = false;
          }
          if (secure) return;
          if (depth > 0 && hasSize && !visible && !winRect.IsEmpty && role != "ControlType.Window" && role != "ControlType.Menu") return;

          AutomationElementCollection children = null;
          try { children = el.CachedChildren; } catch { }
          if (children == null || children.Count == 0) {
            using (cr.Activate()) {
              try { children = el.FindAll(TreeScope.Children, Automation.ControlViewCondition); } catch { }
            }
          }
          if (children != null) {
            for (int i = 0; i < children.Count; i++) {
              if (visited >= maxVisited || DateTime.UtcNow.Ticks >= deadlineTicks) { complete = false; break; }
              walk(children[i], depth + 1);
            }
          }
        } catch {
          complete = false;
        }
      };

      walk(root, 0);

      var rows = new List<Dictionary<string, object>>(300);
      if (interactive.Count <= 300) {
        rows.AddRange(interactive);
      } else {
        var picked = new HashSet<int>();
        for (int i = 0; i < interactive.Count && picked.Count < 32; i++) {
          if (interactive[i].ContainsKey("focused") || (bool)interactive[i]["secure"]) picked.Add(i);
        }
        int slots = 300 - picked.Count;
        double step = (double)interactive.Count / Math.Max(1, slots);
        for (int k = 0; k < slots; k++) {
          int idx = Math.Min(interactive.Count - 1, (int)(k * step));
          while (picked.Contains(idx) && idx + 1 < interactive.Count) idx++;
          picked.Add(idx);
        }
        var sorted = new List<int>(picked);
        sorted.Sort();
        foreach (int idx in sorted) rows.Add(interactive[idx]);
      }
      if (rows.Count < 300 && content.Count > 0) {
        int remain = 300 - rows.Count;
        int start = Math.Max(0, content.Count - remain);
        for (int i = start; i < content.Count; i++) rows.Add(content[i]);
      }
      for (int i = 0; i < rows.Count; i++) rows[i]["id"] = i + 1;

      var res = new Dictionary<string, object> {
        { "elements", rows },
        { "elementsComplete", complete && (interactive.Count + content.Count <= 300) }
      };
      if (capture) {
        var cap = CaptureWindow(hwndVal);
        foreach (var kv in cap) res[kv.Key] = kv.Value;
      }
      return res;
    } finally {
      if (prevDpi != IntPtr.Zero) SetThreadDpiAwarenessContext(prevDpi);
    }
  }

  public static Dictionary<string, object> SemanticAction(
    long hwndVal, int expectedPid, string wantRole, string wantName, string wantNative,
    double bx, double by, double bw, double bh, string op, string button, int clickCount,
    string text, string key, bool clear
  ) {
    IntPtr prevDpi = SetThreadDpiAwarenessContext((IntPtr)(-4));
    try {
      var root = AutomationElement.FromHandle((IntPtr)hwndVal);
      if (root == null || root.Current.ProcessId != expectedPid) {
        return new Dictionary<string, object> { { "error", "target_app_changed" } };
      }
      var walker = TreeWalker.ControlViewWalker;
      AutomationElement matched = null;
      int matches = 0, visited = 0;
      bool sawSecure = false, sawDisabled = false;
      const int maxVisited = 4000;
      long deadlineTicks = DateTime.UtcNow.AddMilliseconds(1500).Ticks;

      Action<AutomationElement, int> find = null;
      find = (el, depth) => {
        if (el == null || sawSecure || matches > 1 || depth > 32 || visited >= maxVisited || DateTime.UtcNow.Ticks >= deadlineTicks) return;
        visited++;
        try {
          var c = el.Current;
          if (c.ProcessId != expectedPid) return;
          var r = c.BoundingRectangle;
          if (!r.IsEmpty && Math.Abs(r.X - bx) <= 3.0 && Math.Abs(r.Y - by) <= 3.0 &&
              Math.Abs(r.Width - bw) <= 3.0 && Math.Abs(r.Height - bh) <= 3.0) {
            if (c.IsPassword) { sawSecure = true; return; }
            string role = c.ControlType != null ? c.ControlType.ProgrammaticName : "";
            string name = c.Name ?? "";
            if (name.Length > 256) name = name.Substring(0, 256);
            string nativeId = "";
            try { var rid = el.GetRuntimeId(); if (rid != null) nativeId = string.Join(".", rid); } catch { }
            bool nativeOK = string.IsNullOrEmpty(wantNative) || nativeId == wantNative;
            if (role == wantRole && name == wantName && nativeOK) {
              if (!c.IsEnabled) sawDisabled = true;
              else {
                matches++;
                matched = (matches == 1) ? el : null;
              }
            }
          }
          if (c.IsPassword) return;
          var child = walker.GetFirstChild(el);
          while (child != null && !sawSecure && matches <= 1 && visited < maxVisited && DateTime.UtcNow.Ticks < deadlineTicks) {
            find(child, depth + 1);
            child = walker.GetNextSibling(child);
          }
        } catch { }
      };

      find(root, 0);
      if (sawSecure) return new Dictionary<string, object> { { "error", "secure_field_requires_manual_input" } };
      if (matches != 1 || matched == null) {
        return new Dictionary<string, object> { { "error", sawDisabled ? "element_disabled" : "semantic_action_unsupported" } };
      }

      if (op == "click") {
        if ((!string.IsNullOrEmpty(button) && button != "left") || clickCount > 1) {
          return new Dictionary<string, object> { { "error", "semantic_action_unsupported" } };
        }
        object invokePat = null, togglePat = null, selectPat = null, expandPat = null;
        bool hasInvoke = matched.TryGetCurrentPattern(InvokePattern.Pattern, out invokePat) && invokePat != null;
        bool hasToggle = !hasInvoke && matched.TryGetCurrentPattern(TogglePattern.Pattern, out togglePat) && togglePat != null;
        bool hasSelect = !hasInvoke && !hasToggle && matched.TryGetCurrentPattern(SelectionItemPattern.Pattern, out selectPat) && selectPat != null;
        bool hasExpand = !hasInvoke && !hasToggle && !hasSelect && matched.TryGetCurrentPattern(ExpandCollapsePattern.Pattern, out expandPat) && expandPat != null;
        if (!hasInvoke && !hasToggle && !hasSelect && !hasExpand) {
          return new Dictionary<string, object> { { "error", "semantic_action_unsupported" } };
        }
        object scrollPat;
        if (matched.TryGetCurrentPattern(ScrollItemPattern.Pattern, out scrollPat) && scrollPat != null) {
          try { ((ScrollItemPattern)scrollPat).ScrollIntoView(); } catch { }
        }
        if (hasInvoke) {
          ((InvokePattern)invokePat).Invoke();
          return new Dictionary<string, object> { { "ok", true } };
        }
        if (hasToggle) {
          ((TogglePattern)togglePat).Toggle();
          return new Dictionary<string, object> { { "ok", true } };
        }
        if (hasSelect) {
          ((SelectionItemPattern)selectPat).Select();
          return new Dictionary<string, object> { { "ok", true } };
        }
        var ecp = (ExpandCollapsePattern)expandPat;
        if (ecp.Current.ExpandCollapseState == ExpandCollapseState.Collapsed) ecp.Expand();
        else ecp.Collapse();
        return new Dictionary<string, object> { { "ok", true } };
      }

      if (op == "type") {
        if (matched.Current.IsPassword) return new Dictionary<string, object> { { "error", "secure_field_requires_manual_input" } };
        bool isMultiline = (text ?? "").IndexOfAny(new[] { '\r', '\n' }) >= 0;
        if (!string.IsNullOrEmpty(key) || (isMultiline && wantRole != "ControlType.Document")) {
          return new Dictionary<string, object> { { "error", "semantic_action_unsupported" } };
        }
        object pat;
        if (matched.TryGetCurrentPattern(ValuePattern.Pattern, out pat) && pat != null) {
          var vp = (ValuePattern)pat;
          if (!vp.Current.IsReadOnly) {
            string orig = vp.Current.Value ?? "";
            if (clear || orig.Length == 0) {
              vp.SetValue(text ?? "");
              string after = vp.Current.Value ?? "";
              if (after == (text ?? "")) return new Dictionary<string, object> { { "ok", true } };
              if (after == orig) return new Dictionary<string, object> { { "error", "semantic_action_unsupported" } };
              return new Dictionary<string, object> { { "error", "semantic_type_partial_mutation" } };
            }
          }
        }
        return new Dictionary<string, object> { { "error", "semantic_action_unsupported" } };
      }
      return new Dictionary<string, object> { { "error", "semantic_action_unsupported" } };
    } finally {
      if (prevDpi != IntPtr.Zero) SetThreadDpiAwarenessContext(prevDpi);
    }
  }
}
'@

function Invoke-WinRTWait($asyncOp, [Type]$resultType) {
  $asTask = ([System.WindowsRuntimeSystemExtensions].GetMethods() | Where-Object {
    $_.Name -eq 'AsTask' -and $_.GetParameters().Count -eq 1 -and $_.GetParameters()[0].ParameterType.Name -eq 'IAsyncOperation`1'
  })[0].MakeGenericMethod($resultType)
  $task = $asTask.Invoke($null, @($asyncOp))
  $task.Wait(4000) | Out-Null
  return $task.Result
}

function Invoke-WindowsOCR([string]$b64, [double]$winW, [double]$winH) {
  $boxes = New-Object 'System.Collections.Generic.List[object]'
  if ([string]::IsNullOrWhiteSpace($b64) -or $winW -le 0 -or $winH -le 0) {
    return @{ boxes = @() }
  }
  $memStream = $null
  $writer = $null
  $softBmp = $null
  try {
    Add-Type -AssemblyName System.Runtime.WindowsRuntime | Out-Null
    $null = [Windows.Media.Ocr.OcrEngine, Windows.Foundation, ContentType=WindowsRuntime]
    $null = [Windows.Graphics.Imaging.BitmapDecoder, Windows.Foundation, ContentType=WindowsRuntime]
    $null = [Windows.Storage.Streams.InMemoryRandomAccessStream, Windows.Foundation, ContentType=WindowsRuntime]
    $null = [Windows.Storage.Streams.DataWriter, Windows.Foundation, ContentType=WindowsRuntime]

    $engine = [Windows.Media.Ocr.OcrEngine]::TryCreateFromUserProfileLanguages()
    if ($null -eq $engine) { return @{ boxes = @() } }
    $bytes = [Convert]::FromBase64String($b64)
    $memStream = New-Object Windows.Storage.Streams.InMemoryRandomAccessStream
    $writer = New-Object Windows.Storage.Streams.DataWriter($memStream.GetOutputStreamAt(0))
    $writer.WriteBytes($bytes)
    $null = Invoke-WinRTWait ($writer.StoreAsync()) ([uint32])
    $decoder = Invoke-WinRTWait ([Windows.Graphics.Imaging.BitmapDecoder]::CreateAsync($memStream)) ([Windows.Graphics.Imaging.BitmapDecoder])
    $softBmp = Invoke-WinRTWait ($decoder.GetSoftwareBitmapAsync()) ([Windows.Graphics.Imaging.SoftwareBitmap])
    $ocrRes = Invoke-WinRTWait ($engine.RecognizeAsync($softBmp)) ([Windows.Media.Ocr.OcrResult])
    $imgW = [double]$softBmp.PixelWidth
    $imgH = [double]$softBmp.PixelHeight
    if ($imgW -le 0 -or $imgH -le 0) { return @{ boxes = @() } }
    $sx = $winW / $imgW
    $sy = $winH / $imgH
    foreach ($line in $ocrRes.Lines) {
      if ($boxes.Count -ge 150) { break }
      $text = ([string]$line.Text).Trim()
      if ($text.Length -eq 0) { continue }
      $minX = 1e9; $minY = 1e9; $maxX = 0.0; $maxY = 0.0
      foreach ($w in $line.Words) {
        $r = $w.BoundingRect
        if ($r.X -lt $minX) { $minX = $r.X }
        if ($r.Y -lt $minY) { $minY = $r.Y }
        if (($r.X + $r.Width) -gt $maxX) { $maxX = $r.X + $r.Width }
        if (($r.Y + $r.Height) -gt $maxY) { $maxY = $r.Y + $r.Height }
      }
      if ($maxX -gt $minX -and $maxY -gt $minY) {
        $boxes.Add(@{
          text = if ($text.Length -gt 256) { $text.Substring(0, 256) } else { $text }
          confidence = 0.9
          bounds = @{ x = $minX * $sx; y = $minY * $sy; width = ($maxX - $minX) * $sx; height = ($maxY - $minY) * $sy }
        })
      }
    }
  } catch { } finally {
    if ($null -ne $softBmp) { try { $softBmp.Dispose() } catch { } }
    if ($null -ne $writer) { try { $writer.Dispose() } catch { } }
    if ($null -ne $memStream) { try { $memStream.Dispose() } catch { } }
  }
  return @{ boxes = @($boxes.ToArray()) }
}

[Console]::Out.WriteLine('{"ready":true}')
[Console]::Out.Flush()

while ($null -ne ($line = [Console]::In.ReadLine())) {
  if ([string]::IsNullOrWhiteSpace($line)) { continue }
  try {
    $req = $line | ConvertFrom-Json
    $op = [string]$req.operation
    $resp = $null
    if ($op -eq 'inspect') {
      $resp = [HoxiDesktopWorker]::InspectWindow([long]$req.window, [int]$req.process, [bool]$req.capture)
    } elseif ($op -eq 'capture') {
      $resp = [HoxiDesktopWorker]::CaptureWindow([long]$req.window)
    } elseif ($op -eq 'capture_region') {
      $r = $req.region
      $resp = [HoxiDesktopWorker]::CaptureWindowRegion([long]$req.window, $true, [double]$r.x, [double]$r.y, [double]$r.width, [double]$r.height)
    } elseif ($op -eq 'focused') {
      $focused = [System.Windows.Automation.AutomationElement]::FocusedElement
      if ($null -eq $focused -or $focused.Current.ProcessId -ne [int]$req.process) {
        $resp = @{ error = 'target_app_changed' }
      } else {
        $resp = @{ secure = [bool]$focused.Current.IsPassword }
      }
    } elseif ($op -eq 'semantic') {
      $el = $req.element
      $act = $req.action
      $b = $el.bounds
      $resp = [HoxiDesktopWorker]::SemanticAction(
        [long]$req.window, [int]$req.process,
        [string]$el.role, [string]$el.name, [string]$el.nativeID,
        [double]$b.x, [double]$b.y, [double]$b.width, [double]$b.height,
        [string]$act.action, [string]$act.button, [int]$act.clickCount,
        [string]$act.text, [string]$act.key, [bool]$act.clear
      )
    } elseif ($op -eq 'ocr') {
      $resp = Invoke-WindowsOCR ([string]$req.image) ([double]$req.windowWidth) ([double]$req.windowHeight)
    } else {
      $resp = @{ error = 'unsupported_operation' }
    }
    [Console]::Out.WriteLine(($resp | ConvertTo-Json -Depth 10 -Compress))
    [Console]::Out.Flush()
  } catch {
    $msg = if ($_.Exception.InnerException) { $_.Exception.InnerException.Message } else { $_.Exception.Message }
    [Console]::Out.WriteLine((@{ error = [string]$msg } | ConvertTo-Json -Compress))
    [Console]::Out.Flush()
  }
}
