Unicode true

####
## Hoxi Windows NSIS Installer (build/windows/installer/project.nsi)
##
## Minimalist studio-grade 1-click installer built on stock MUI2 + nsDialogs:
##   - Seamless Windows 11 DWM rounded corners, soft pearl border, and unified
##     #F4F8FF titlebar that merges invisibly into the dot-matrix Hoxi hero.
##   - Borderless modern controls across all pages (Install, Progress, Finish,
##     and Uninstall): custom anti-aliased Hoxi-blue CTA pill with soft ambient
##     shadow, borderless options toggle, soft-slate rounded path input, and a
##     sleek rounded Hoxi-blue progress bar. Zero black borders or etched lines.
##   - DPI-aware smooth HALFTONE bitmap scaling and dynamic window expansion
##     for the collapsible Custom Options drawer.
##
## Defaults to per-user installation (%LOCALAPPDATA%\Programs\Hoxi) so that:
##   1. Installation does not require UAC Administrator elevation.
##   2. Hoxi's in-app Windows self-updater (internal/updater/native_windows.go)
##      can stage and atomically replace Hoxi.exe in $INSTDIR.
##   3. Lean single-binary pure-Go Hoxi.exe by default (embedded pure-Go SQLite
##      and native agent); opencode.exe and sqlite3.exe are omitted unless
##      explicitly staged into tmp\.
####

!ifndef INFO_COMPANYNAME
    !define INFO_COMPANYNAME "Hoxi"
!endif
!ifndef UNINST_KEY_NAME
    !define UNINST_KEY_NAME "Hoxi"
!endif
!ifndef WAILS_INSTALL_SCOPE
    !define WAILS_INSTALL_SCOPE "user"
!endif
!ifndef REQUEST_EXECUTION_LEVEL
    !define REQUEST_EXECUTION_LEVEL "user"
!endif

!ifndef ARG_HOXI_OPENCODE_BINARY
  !if /FileExists "tmp\opencode.exe"
    !define ARG_HOXI_OPENCODE_BINARY "tmp\opencode.exe"
  !endif
!endif

!ifndef ARG_HOXI_SQLITE_BINARY
  !if /FileExists "tmp\sqlite3.exe"
    !define ARG_HOXI_SQLITE_BINARY "tmp\sqlite3.exe"
  !else if /FileExists "tmp\sqlite\sqlite3.exe"
    !define ARG_HOXI_SQLITE_BINARY "tmp\sqlite\sqlite3.exe"
  !endif
!endif

!include "wails_tools.nsh"
!include "MUI2.nsh"
!include "nsDialogs.nsh"
!include "LogicLib.nsh"
!include "WinMessages.nsh"

!define /ifndef PBM_SETBARCOLOR 0x0409
!define /ifndef PBM_SETBKCOLOR  0x2001

# The version information for these two must consist of 4 numeric parts
VIProductVersion "${INFO_PRODUCTVERSION}.0"
VIFileVersion    "${INFO_PRODUCTVERSION}.0"

VIAddVersionKey "CompanyName"     "${INFO_COMPANYNAME}"
VIAddVersionKey "FileDescription" "${INFO_PRODUCTNAME} Setup"
VIAddVersionKey "ProductVersion"  "${INFO_PRODUCTVERSION}"
VIAddVersionKey "FileVersion"     "${INFO_PRODUCTVERSION}"
VIAddVersionKey "LegalCopyright"  "${INFO_COPYRIGHT}"
VIAddVersionKey "ProductName"     "${INFO_PRODUCTNAME}"

# Enable HiDPI support & flat modern visual theme
ManifestDPIAware true
XPStyle on
BrandingText " "

# Modern UI 2 light minimalist styling
!define MUI_ICON "..\icon.ico"
!define MUI_UNICON "..\icon.ico"
!define MUI_BGCOLOR "FFFFFF"
!define MUI_TEXTCOLOR "1E293B"
!define MUI_HEADERIMAGE
!define MUI_HEADERIMAGE_RIGHT
!define MUI_HEADERIMAGE_BITMAP "header.bmp"
!define MUI_WELCOMEFINISHPAGE_BITMAP "wizard.bmp"
!define MUI_INSTFILESPAGE_COLORS "FFFFFF 1E293B"
!define MUI_CUSTOMFUNCTION_GUIINIT HoxiOnGUIInit
!define MUI_CUSTOMFUNCTION_UNGUIINIT un.HoxiOnGUIInit

# Shared UI state & control handles
Var Dialog
Var BannerCtrl
Var BannerBmp
Var TitleLabel
Var SubtitleLabel
Var InstallBtnBg
Var InstallBtnLabel
Var PrimaryBtnBmp
Var CustomToggleBtn
Var HiddenDefaultBtn
Var DividerCtrl
Var DividerBmp
Var DirLabel
Var DirBoxBg
Var InputBoxBmp
Var DirEdit
Var BrowseBtnBg
Var BrowseBtnLabel
Var SecondaryBtnBmp
Var DesktopCheckIcon
Var DesktopCheckLabel
Var DesktopCheckBmp
Var AddPathCheckIcon
Var AddPathCheckLabel
Var AddPathCheckBmp
Var LaunchBtnBg
Var LaunchBtnLabel
Var CloseFinishBtn
Var InstBannerCtrl
Var InstBannerBmp
Var InstTitleCtrl
Var InstSubtitleCtrl

# Shared fonts & DPI-exact window metrics
Var TitleFont
Var InstTitleFont
Var TaglineFont
Var SubtitleFont
Var BtnFont
Var BaseWinW
Var BaseWinH
Var BaseClientW
Var BaseClientH
Var ExpandDeltaPx
Var CustomExpanded
Var CreateDesktopShortcut
Var AddToUserPath

# Custom 1-click install page -> Seamless progress card -> Custom 1-click finish page
Page custom HoxiQuickInstallPageCreate HoxiQuickInstallPageLeave
!define MUI_PAGE_CUSTOMFUNCTION_SHOW HoxiInstFilesPageShow
!define MUI_PAGE_CUSTOMFUNCTION_LEAVE HoxiInstFilesPageLeave
!insertmacro MUI_PAGE_INSTFILES
Page custom HoxiFinishPageCreate HoxiFinishPageLeave

!define MUI_PAGE_CUSTOMFUNCTION_SHOW un.HoxiInstFilesPageShow
!define MUI_PAGE_CUSTOMFUNCTION_LEAVE un.HoxiInstFilesPageLeave
!insertmacro MUI_UNPAGE_INSTFILES

# SimpChinese first so Chinese Windows defaults naturally to Chinese copy, with full English support
!insertmacro MUI_LANGUAGE "SimpChinese"
!insertmacro MUI_LANGUAGE "English"

LangString HOXI_SUBTITLE ${LANG_SIMPCHINESE} "${U+6781}${U+901F}${U+3001}${U+8F7B}${U+91CF}${U+7684}${U+539F}${U+751F} AI ${U+5DE5}${U+7A0B}${U+6307}${U+6325}${U+4E2D}${U+5FC3}"
LangString HOXI_SUBTITLE ${LANG_ENGLISH}     "Fast, minimalist command center for parallel AI engineering"

LangString HOXI_INSTALL_NOW ${LANG_SIMPCHINESE} "${U+7ACB}${U+5373}${U+5B89}${U+88C5}"
LangString HOXI_INSTALL_NOW ${LANG_ENGLISH}     "Install Now"

LangString HOXI_CUSTOM_COLLAPSED ${LANG_SIMPCHINESE} "${U+81EA}${U+5B9A}${U+4E49}${U+9009}${U+9879} ${U+25BE}"
LangString HOXI_CUSTOM_COLLAPSED ${LANG_ENGLISH}     "Custom Options ${U+25BE}"

LangString HOXI_CUSTOM_EXPANDED ${LANG_SIMPCHINESE} "${U+6536}${U+8D77}${U+9009}${U+9879} ${U+25B4}"
LangString HOXI_CUSTOM_EXPANDED ${LANG_ENGLISH}     "Hide Options ${U+25B4}"

LangString HOXI_OPT_DIR_LABEL ${LANG_SIMPCHINESE} "${U+5B89}${U+88C5}${U+4F4D}${U+7F6E}"
LangString HOXI_OPT_DIR_LABEL ${LANG_ENGLISH}     "Install Location"

LangString HOXI_BROWSE_BTN ${LANG_SIMPCHINESE} "${U+6D4F}${U+89C8}..."
LangString HOXI_BROWSE_BTN ${LANG_ENGLISH}     "Browse..."

LangString HOXI_BROWSE_TITLE ${LANG_SIMPCHINESE} "${U+9009}${U+62E9} ${INFO_PRODUCTNAME} ${U+5B89}${U+88C5}${U+76EE}${U+5F55}"
LangString HOXI_BROWSE_TITLE ${LANG_ENGLISH}     "Select ${INFO_PRODUCTNAME} installation folder"

LangString HOXI_OPT_DESKTOP ${LANG_SIMPCHINESE} "${U+521B}${U+5EFA}${U+684C}${U+9762}${U+5FEB}${U+6377}${U+65B9}${U+5F0F}"
LangString HOXI_OPT_DESKTOP ${LANG_ENGLISH}     "Create desktop shortcut"

LangString HOXI_OPT_PATH ${LANG_SIMPCHINESE} "${U+6DFB}${U+52A0}${U+5230}${U+7528}${U+6237} PATH ${U+73AF}${U+5883}${U+53D8}${U+91CF}"
LangString HOXI_OPT_PATH ${LANG_ENGLISH}     "Add to user PATH environment variable"

LangString HOXI_INSTALLING_TITLE ${LANG_SIMPCHINESE} "${U+6B63}${U+5728}${U+5B89}${U+88C5} ${INFO_PRODUCTNAME}..."
LangString HOXI_INSTALLING_TITLE ${LANG_ENGLISH}     "Installing ${INFO_PRODUCTNAME}..."

LangString HOXI_INSTALLING_SUBTITLE ${LANG_SIMPCHINESE} "${U+6B63}${U+5728}${U+914D}${U+7F6E}${U+8FD0}${U+884C}${U+73AF}${U+5883}${U+FF0C}${U+8BF7}${U+7A0D}${U+5019}..."
LangString HOXI_INSTALLING_SUBTITLE ${LANG_ENGLISH}     "Setting up your workspace, please wait..."

LangString HOXI_FINISH_TITLE ${LANG_SIMPCHINESE} "${INFO_PRODUCTNAME} ${U+5B89}${U+88C5}${U+5B8C}${U+6210}"
LangString HOXI_FINISH_TITLE ${LANG_ENGLISH}     "${INFO_PRODUCTNAME} is Ready"

LangString HOXI_FINISH_SUBTITLE ${LANG_SIMPCHINESE} "${U+4E00}${U+5207}${U+51C6}${U+5907}${U+5C31}${U+7EEA}${U+FF0C}${U+5373}${U+523B}${U+5F00}${U+542F}${U+9AD8}${U+6548} AI ${U+5DE5}${U+7A0B}${U+4F53}${U+9A8C}"
LangString HOXI_FINISH_SUBTITLE ${LANG_ENGLISH}     "Everything is set up and ready to go"

LangString HOXI_LAUNCH_NOW ${LANG_SIMPCHINESE} "${U+7ACB}${U+5373}${U+4F53}${U+9A8C}"
LangString HOXI_LAUNCH_NOW ${LANG_ENGLISH}     "Launch ${INFO_PRODUCTNAME}"

LangString HOXI_CLOSE_NOW ${LANG_SIMPCHINESE} "${U+5B8C}${U+6210}${U+5E76}${U+5173}${U+95ED}"
LangString HOXI_CLOSE_NOW ${LANG_ENGLISH}     "Close"

LangString HOXI_UNINSTALLING_TITLE ${LANG_SIMPCHINESE} "${U+6B63}${U+5728}${U+5378}${U+8F7D} ${INFO_PRODUCTNAME}..."
LangString HOXI_UNINSTALLING_TITLE ${LANG_ENGLISH}     "Uninstalling ${INFO_PRODUCTNAME}..."

LangString HOXI_UNINSTALLING_SUBTITLE ${LANG_SIMPCHINESE} "${U+6B63}${U+5728}${U+6E05}${U+7406}${U+7A0B}${U+5E8F}${U+6587}${U+4EF6}${U+FF0C}${U+8BF7}${U+7A0D}${U+5019}..."
LangString HOXI_UNINSTALLING_SUBTITLE ${LANG_ENGLISH}     "Removing application files, please wait..."

Name "${INFO_PRODUCTNAME}"
Caption "${INFO_PRODUCTNAME}"
UninstallCaption "${INFO_PRODUCTNAME}"
OutFile "..\..\bin\${INFO_PROJECTNAME}-${ARCH}-installer.exe"
!ifdef WAILS_INSTALL_SCOPE
  !if "${WAILS_INSTALL_SCOPE}" == "user"
    InstallDir "$LOCALAPPDATA\Programs\${INFO_PRODUCTNAME}"
  !else
    InstallDir "$PROGRAMFILES64\${INFO_COMPANYNAME}\${INFO_PRODUCTNAME}"
  !endif
!else
  InstallDir "$LOCALAPPDATA\Programs\${INFO_PRODUCTNAME}"
!endif

# Hide verbose file extraction log for a clean minimalist progress card
ShowInstDetails nevershow
ShowUninstDetails nevershow

Function .onInit
    !insertmacro wails.checkArchitecture
    InitPluginsDir
    File "/oname=$PLUGINSDIR\banner.bmp" "banner.bmp"
    File "/oname=$PLUGINSDIR\btn_primary.bmp" "btn_primary.bmp"
    File "/oname=$PLUGINSDIR\btn_secondary.bmp" "btn_secondary.bmp"
    File "/oname=$PLUGINSDIR\input_box.bmp" "input_box.bmp"
    File "/oname=$PLUGINSDIR\divider.bmp" "divider.bmp"
    File "/oname=$PLUGINSDIR\chk_on.bmp" "chk_on.bmp"
    File "/oname=$PLUGINSDIR\chk_off.bmp" "chk_off.bmp"
    StrCpy $CustomExpanded "0"
    StrCpy $CreateDesktopShortcut "${BST_CHECKED}"
    StrCpy $AddToUserPath "${BST_CHECKED}"
    StrCpy $DesktopCheckBmp 0
    StrCpy $AddPathCheckBmp 0
    StrCpy $InstBannerBmp 0
FunctionEnd

Function un.onInit
    InitPluginsDir
    File "/oname=$PLUGINSDIR\banner.bmp" "banner.bmp"
    StrCpy $InstBannerBmp 0
FunctionEnd

!macro hoxi.applyWindowChrome
    # Remove WS_MINIMIZEBOX so Windows 10/11 hides the disabled maximize square
    # and shows only a clean minimal Close button in the top-right corner.
    ${NSD_RemoveStyle} $HWNDPARENT ${WS_MINIMIZEBOX}
    System::Call 'user32::SetWindowPos(p $HWNDPARENT, p 0, i 0, i 0, i 0, i 0, i 0x0027)'

    # Force light immersive chrome even when Windows is in Dark Mode,
    # enable native Windows 11 rounded corners, paint the titlebar pure #FFFFFF
    # to merge seamlessly with banner.bmp on both Win10 & Win11, and soften the
    # outer border to cool slate #E2E8F0 (COLORREF = 0x00BBGGRR).
    System::Call 'dwmapi::DwmSetWindowAttribute(p $HWNDPARENT, i 20, *i 0, i 4)'
    System::Call 'dwmapi::DwmSetWindowAttribute(p $HWNDPARENT, i 33, *i 2, i 4)'
    System::Call 'dwmapi::DwmSetWindowAttribute(p $HWNDPARENT, i 34, *i 0x00F0E8E2, i 4)'
    System::Call 'dwmapi::DwmSetWindowAttribute(p $HWNDPARENT, i 35, *i 0x00FFFFFF, i 4)'
    System::Call 'dwmapi::DwmSetWindowAttribute(p $HWNDPARENT, i 36, *i 0x00FFFFFF, i 4)'

    SetCtlColors $HWNDPARENT 0x1E293B 0xFFFFFF

    # Snapshot initial outer window & client dimensions for DPI-exact layout
    System::Call '*(i 0, i 0, i 0, i 0) p .r0'
    ${If} $0 P<> 0
        System::Call 'user32::GetWindowRect(p $HWNDPARENT, p $0) i .r1'
        ${If} $1 <> 0
            System::Call '*$0(i .r2, i .r3, i .r4, i .r5)'
            IntOp $BaseWinW $4 - $2
            IntOp $BaseWinH $5 - $3
        ${EndIf}
        System::Call 'user32::GetClientRect(p $HWNDPARENT, p $0) i .r1'
        ${If} $1 <> 0
            System::Call '*$0(i, i, i .r4, i .r5)'
            StrCpy $BaseClientW $4
            StrCpy $BaseClientH $5
        ${EndIf}
        System::Free $0
    ${EndIf}

    # Create shared typography handles once per session
    CreateFont $TitleFont     "Microsoft YaHei UI" "13" "700"
    CreateFont $InstTitleFont "Microsoft YaHei UI" "12" "700"
    CreateFont $TaglineFont   "Microsoft YaHei UI" "10" "400"
    CreateFont $SubtitleFont  "Microsoft YaHei UI" "9"  "400"
    CreateFont $BtnFont       "Microsoft YaHei UI" "11" "700"
!macroend

Function HoxiOnGUIInit
    !insertmacro hoxi.applyWindowChrome
FunctionEnd

Function un.HoxiOnGUIInit
    !insertmacro hoxi.applyWindowChrome
FunctionEnd

!macro hoxi.hideStandardWizardFooter
    # Hide standard Back / Next / Cancel buttons, header, branding, and all
    # etched divider lines (1035/1036/1045) so every page renders as a clean
    # full-bleed modern card.
    GetDlgItem $0 $HWNDPARENT 1
    ShowWindow $0 ${SW_HIDE}
    GetDlgItem $0 $HWNDPARENT 2
    ShowWindow $0 ${SW_HIDE}
    GetDlgItem $0 $HWNDPARENT 3
    ShowWindow $0 ${SW_HIDE}
    GetDlgItem $0 $HWNDPARENT 1028
    ShowWindow $0 ${SW_HIDE}
    GetDlgItem $0 $HWNDPARENT 1034
    ShowWindow $0 ${SW_HIDE}
    GetDlgItem $0 $HWNDPARENT 1035
    ShowWindow $0 ${SW_HIDE}
    GetDlgItem $0 $HWNDPARENT 1036
    ShowWindow $0 ${SW_HIDE}
    GetDlgItem $0 $HWNDPARENT 1037
    ShowWindow $0 ${SW_HIDE}
    GetDlgItem $0 $HWNDPARENT 1038
    ShowWindow $0 ${SW_HIDE}
    GetDlgItem $0 $HWNDPARENT 1039
    ShowWindow $0 ${SW_HIDE}
    GetDlgItem $0 $HWNDPARENT 1045
    ShowWindow $0 ${SW_HIDE}
    GetDlgItem $0 $HWNDPARENT 1046
    ShowWindow $0 ${SW_HIDE}
    GetDlgItem $0 $HWNDPARENT 1256
    ShowWindow $0 ${SW_HIDE}
!macroend

!macro hoxi.defineSmoothBitmapFunc UN
Function ${UN}HoxiSetSmoothBitmap
    Exch $R1 ; imagePath
    Exch
    Exch $R0 ; hCtrl
    Push $R2
    Push $R3
    Push $R4
    Push $R5
    Push $R6
    Push $R7
    Push $R8
    Push $R9
    Push $0
    Push $1
    Push $2

    StrCpy $R9 0

    System::Call '*(i 0, i 0, i 0, i 0) p .r0'
    ${If} $0 P<> 0
        System::Call 'user32::GetClientRect(p $R0, p $0) i .r1'
        ${If} $1 <> 0
            System::Call '*$0(i, i, i .R2, i .R3)'
        ${Else}
            StrCpy $R2 0
            StrCpy $R3 0
        ${EndIf}
        System::Free $0
    ${Else}
        StrCpy $R2 0
        StrCpy $R3 0
    ${EndIf}

    ${If} $R2 > 0
    ${AndIf} $R3 > 0
        # LR_LOADFROMFILE | LR_CREATEDIBSECTION = 0x2010; pass R1 directly so spaces/quotes in %TEMP% never break parsing
        System::Call 'user32::LoadImageW(p 0, w R1, i 0, i 0, i 0, i 0x2010) p .R4'
        ${If} $R4 P<> 0
            !if ${NSIS_PTR_SIZE} == 8
                System::Call '*(i 0, i 0, i 0, i 0, &i2 0, &i2 0, i 0, p 0) p .r0'
                StrCpy $2 32
            !else
                System::Call '*(i 0, i 0, i 0, i 0, &i2 0, &i2 0, p 0) p .r0'
                StrCpy $2 24
            !endif
            ${If} $0 P<> 0
                System::Call 'gdi32::GetObjectW(p $R4, i $2, p $0) i .r1'
                ${If} $1 > 0
                    System::Call '*$0(i, i .R5, i .R6)'
                ${Else}
                    StrCpy $R5 0
                    StrCpy $R6 0
                ${EndIf}
                System::Free $0
            ${Else}
                StrCpy $R5 0
                StrCpy $R6 0
            ${EndIf}

            ${If} $R5 > 0
            ${AndIf} $R6 > 0
                System::Call 'user32::GetDC(p 0) p .r0'
                ${If} $0 P<> 0
                    System::Call 'gdi32::CreateCompatibleDC(p $0) p .R7'
                    System::Call 'gdi32::CreateCompatibleDC(p $0) p .R8'
                    System::Call 'gdi32::CreateCompatibleBitmap(p $0, i $R2, i $R3) p .R9'
                    ${If} $R7 P<> 0
                    ${AndIf} $R8 P<> 0
                    ${AndIf} $R9 P<> 0
                        System::Call 'gdi32::SelectObject(p $R7, p $R4) p .r1'
                        System::Call 'gdi32::SelectObject(p $R8, p $R9) p .r2'
                        System::Call 'gdi32::SetStretchBltMode(p $R8, i 4)'
                        System::Call 'gdi32::SetBrushOrgEx(p $R8, i 0, i 0, p 0)'
                        System::Call 'gdi32::StretchBlt(p $R8, i 0, i 0, i $R2, i $R3, p $R7, i 0, i 0, i $R5, i $R6, i 0x00CC0020)'
                        System::Call 'gdi32::SelectObject(p $R7, p $1)'
                        System::Call 'gdi32::SelectObject(p $R8, p $2)'
                    ${Else}
                        ${If} $R9 P<> 0
                            System::Call 'gdi32::DeleteObject(p $R9)'
                            StrCpy $R9 0
                        ${EndIf}
                    ${EndIf}
                    ${If} $R7 P<> 0
                        System::Call 'gdi32::DeleteDC(p $R7)'
                    ${EndIf}
                    ${If} $R8 P<> 0
                        System::Call 'gdi32::DeleteDC(p $R8)'
                    ${EndIf}
                    System::Call 'user32::ReleaseDC(p 0, p $0)'
                ${EndIf}
            ${EndIf}
            System::Call 'gdi32::DeleteObject(p $R4)'
        ${EndIf}
    ${EndIf}

    ${If} $R9 P<> 0
        SendMessage $R0 ${STM_SETIMAGE} ${IMAGE_BITMAP} $R9
    ${Else}
        ${NSD_SetStretchedImage} $R0 "$R1" $R9
    ${EndIf}

    StrCpy $R0 $R9
    Pop $2
    Pop $1
    Pop $0
    Pop $R9
    Pop $R8
    Pop $R7
    Pop $R6
    Pop $R5
    Pop $R4
    Pop $R3
    Pop $R2
    Exch $R0
    Exch
    Pop $R1
FunctionEnd
!macroend

!insertmacro hoxi.defineSmoothBitmapFunc ""
!insertmacro hoxi.defineSmoothBitmapFunc "un."

!macro hoxi.setSmoothBitmap UN CTRL PATH OUTVAR
    Push ${CTRL}
    Push "${PATH}"
    Call ${UN}HoxiSetSmoothBitmap
    Pop ${OUTVAR}
!macroend

!macro hoxi.bringToFront CTRL
    # SWP_NOMOVE | SWP_NOSIZE | SWP_NOACTIVATE = 0x0013; HWND_TOP = 0
    System::Call 'user32::SetWindowPos(p ${CTRL}, p 0, i 0, i 0, i 0, i 0, i 0x0013)'
!macroend

!macro hoxi.restoreCompactWindow
    ${If} $BaseWinW > 0
    ${AndIf} $BaseWinH > 0
        # SWP_NOMOVE | SWP_NOZORDER | SWP_NOACTIVATE = 0x0016
        System::Call 'user32::SetWindowPos(p $HWNDPARENT, p 0, i 0, i 0, i $BaseWinW, i $BaseWinH, i 0x0016)'
    ${EndIf}
!macroend

!macro hoxi.mapDialogRect DLG L T R B
    System::Call '*(i ${L}, i ${T}, i ${R}, i ${B}) p .r0'
    ${If} $0 P<> 0
        System::Call 'user32::MapDialogRect(p ${DLG}, p $0)'
        System::Call '*$0(i .R0, i .R1, i .R2, i .R3)'
        System::Free $0
    ${Else}
        StrCpy $R0 0
        StrCpy $R1 0
        StrCpy $R2 0
        StrCpy $R3 0
    ${EndIf}
!macroend

!macro hoxi.styleInstFilesPage UN TITLE_TEXT SUBTITLE_TEXT
    !insertmacro hoxi.hideStandardWizardFooter
    !insertmacro hoxi.restoreCompactWindow

    # Expand the inner instfiles dialog to cover the entire window cleanly
    ${If} $BaseClientW > 0
    ${AndIf} $BaseClientH > 0
        System::Call 'user32::MoveWindow(p $mui.InstFilesPage, i 0, i 0, i $BaseClientW, i $BaseClientH, i 1)'
    ${EndIf}
    SetCtlColors $mui.InstFilesPage 0x1E293B 0xFFFFFF
    SetCtlColors $HWNDPARENT 0x1E293B 0xFFFFFF

    ShowWindow $mui.InstFilesPage.ShowLogButton ${SW_HIDE}
    ShowWindow $mui.InstFilesPage.Log ${SW_HIDE}

    # Top seamless Hoxi dot-matrix hero banner (0u, 0u, 331u, 92u)
    !insertmacro hoxi.mapDialogRect $mui.InstFilesPage 0 0 331 92
    # WS_CHILD | WS_VISIBLE | WS_CLIPSIBLINGS | SS_BITMAP = 0x5400000E
    System::Call 'user32::CreateWindowExW(i 0, w "STATIC", w "", i 0x5400000E, i 0, i 0, i $BaseClientW, i $R3, p $mui.InstFilesPage, p 2001, p 0, p 0) p .r1'
    StrCpy $InstBannerCtrl $1
    !insertmacro hoxi.setSmoothBitmap "${UN}" $InstBannerCtrl "$PLUGINSDIR\banner.bmp" $InstBannerBmp

    # Centered bold title (0u, 100u, 331u, 18u)
    !insertmacro hoxi.mapDialogRect $mui.InstFilesPage 0 100 331 118
    IntOp $R3 $R3 - $R1
    # WS_CHILD | WS_VISIBLE | WS_CLIPSIBLINGS | SS_CENTER = 0x54000001
    System::Call 'user32::CreateWindowExW(i 0, w "STATIC", w "", i 0x54000001, i 0, i $R1, i $BaseClientW, i $R3, p $mui.InstFilesPage, p 2002, p 0, p 0) p .r1'
    StrCpy $InstTitleCtrl $1
    SendMessage $InstTitleCtrl ${WM_SETTEXT} 0 "STR:${TITLE_TEXT}"
    SendMessage $InstTitleCtrl ${WM_SETFONT} $InstTitleFont 1
    SetCtlColors $InstTitleCtrl 0x0F172A 0xFFFFFF

    # Centered quiet subtitle (0u, 121u, 331u, 14u)
    !insertmacro hoxi.mapDialogRect $mui.InstFilesPage 0 121 331 135
    IntOp $R3 $R3 - $R1
    System::Call 'user32::CreateWindowExW(i 0, w "STATIC", w "", i 0x54000001, i 0, i $R1, i $BaseClientW, i $R3, p $mui.InstFilesPage, p 2003, p 0, p 0) p .r1'
    StrCpy $InstSubtitleCtrl $1
    SendMessage $InstSubtitleCtrl ${WM_SETTEXT} 0 "STR:${SUBTITLE_TEXT}"
    SendMessage $InstSubtitleCtrl ${WM_SETFONT} $SubtitleFont 1
    SetCtlColors $InstSubtitleCtrl 0x64748B 0xFFFFFF

    # Sleek borderless rounded Hoxi-blue progress bar (44u, 148u, 243u, 8u)
    # Clip an inset round-rect region to eliminate classic Win32 EDGE_SUNKEN bevel lines.
    !insertmacro hoxi.mapDialogRect $mui.InstFilesPage 44 148 287 156
    IntOp $R2 $R2 - $R0
    IntOp $R3 $R3 - $R1
    ${NSD_RemoveStyle} $mui.InstFilesPage.ProgressBar ${WS_BORDER}
    ${NSD_RemoveExStyle} $mui.InstFilesPage.ProgressBar 0x00020200
    # SWP_NOMOVE | SWP_NOSIZE | SWP_NOZORDER | SWP_FRAMECHANGED = 0x0027
    System::Call 'user32::SetWindowPos(p $mui.InstFilesPage.ProgressBar, p 0, i 0, i 0, i 0, i 0, i 0x0027)'
    System::Call 'uxtheme::SetWindowTheme(p $mui.InstFilesPage.ProgressBar, w "", w "")'
    SendMessage $mui.InstFilesPage.ProgressBar ${PBM_SETBKCOLOR} 0 0x00FEF0E8
    SendMessage $mui.InstFilesPage.ProgressBar ${PBM_SETBARCOLOR} 0 0x00EB6325
    System::Call 'user32::MoveWindow(p $mui.InstFilesPage.ProgressBar, i $R0, i $R1, i $R2, i $R3, i 1)'
    IntOp $R4 $R3 / 6
    ${If} $R4 < 2
        StrCpy $R4 2
    ${EndIf}
    IntOp $R5 $R2 - $R4
    IntOp $R6 $R3 - $R4
    IntOp $R7 $R6 - $R4
    System::Call 'gdi32::CreateRoundRectRgn(i $R4, i $R4, i $R5, i $R6, i $R7, i $R7) p .r1'
    ${If} $1 P<> 0
        System::Call 'user32::SetWindowRgn(p $mui.InstFilesPage.ProgressBar, p $1, i 1)'
    ${EndIf}

    # Quiet centered live status line beneath the progress pill (28u, 165u, 275u, 14u)
    !insertmacro hoxi.mapDialogRect $mui.InstFilesPage 28 165 303 179
    IntOp $R2 $R2 - $R0
    IntOp $R3 $R3 - $R1
    ${NSD_RemoveStyle} $mui.InstFilesPage.Text ${SS_LEFTNOWORDWRAP}
    ${NSD_AddStyle} $mui.InstFilesPage.Text ${SS_CENTER}|${SS_ENDELLIPSIS}|${SS_NOPREFIX}
    SendMessage $mui.InstFilesPage.Text ${WM_SETFONT} $SubtitleFont 1
    SetCtlColors $mui.InstFilesPage.Text 0x94A3B8 0xFFFFFF
    System::Call 'user32::MoveWindow(p $mui.InstFilesPage.Text, i $R0, i $R1, i $R2, i $R3, i 1)'
!macroend

Function HoxiQuickInstallPageCreate
    !insertmacro hoxi.hideStandardWizardFooter
    !insertmacro hoxi.restoreCompactWindow

    nsDialogs::Create 1044
    Pop $Dialog
    ${If} $Dialog == error
        Abort
    ${EndIf}
    ${If} $BaseClientW > 0
    ${AndIf} $BaseClientH > 0
        System::Call 'user32::MoveWindow(p $Dialog, i 0, i 0, i $BaseClientW, i $BaseClientH, i 0)'
    ${EndIf}
    SetCtlColors $Dialog 0x1E293B 0xFFFFFF
    SetCtlColors $HWNDPARENT 0x1E293B 0xFFFFFF

    # Compute DPI-exact pixel height for the expandable options drawer (76u)
    !insertmacro hoxi.mapDialogRect $Dialog 0 0 0 76
    StrCpy $ExpandDeltaPx $R3

    # Top hero brand banner (seamless #F4F8FF top -> dot-matrix Hoxi -> #FFFFFF)
    ${NSD_CreateBitmap} 0u 0u 100% 92u ""
    Pop $BannerCtrl
    !insertmacro hoxi.setSmoothBitmap "" $BannerCtrl "$PLUGINSDIR\banner.bmp" $BannerBmp

    # Subtitle tagline beneath the dot-matrix Hoxi hero
    ${NSD_CreateLabel} 0u 94u 100% 16u "$(HOXI_SUBTITLE)"
    Pop $TitleLabel
    ${NSD_AddStyle} $TitleLabel ${SS_CENTER}
    SendMessage $TitleLabel ${WM_SETFONT} $TaglineFont 1
    SetCtlColors $TitleLabel 0x334155 0xFFFFFF

    # Quiet version stamp anchored gently under the tagline
    ${NSD_CreateLabel} 0u 112u 100% 13u "v${INFO_PRODUCTVERSION}"
    Pop $SubtitleLabel
    ${NSD_AddStyle} $SubtitleLabel ${SS_CENTER}
    SendMessage $SubtitleLabel ${WM_SETFONT} $SubtitleFont 1
    SetCtlColors $SubtitleLabel 0x94A3B8 0xFFFFFF

    # Primary 1-click "Install Now" CTA: front ClearType white label + anti-aliased blue pill behind
    ${NSD_CreateLabel} 107u 139u 117u 19u "$(HOXI_INSTALL_NOW)"
    Pop $InstallBtnLabel
    ${NSD_AddStyle} $InstallBtnLabel ${SS_CENTER}|${SS_CENTERIMAGE}|${SS_NOTIFY}
    ${NSD_RemoveExStyle} $InstallBtnLabel ${WS_EX_TRANSPARENT}
    SendMessage $InstallBtnLabel ${WM_SETFONT} $BtnFont 1
    SetCtlColors $InstallBtnLabel 0xFFFFFF 0x2563EB
    ${NSD_OnClick} $InstallBtnLabel HoxiOnClickInstallNow

    ${NSD_CreateBitmap} 87u 132u 157u 40u ""
    Pop $InstallBtnBg
    !insertmacro hoxi.setSmoothBitmap "" $InstallBtnBg "$PLUGINSDIR\btn_primary.bmp" $PrimaryBtnBmp
    ${NSD_OnClick} $InstallBtnBg HoxiOnClickInstallNow
    !insertmacro hoxi.bringToFront $InstallBtnLabel

    # Borderless "Custom Options" toggle
    ${NSD_CreateLabel} 95u 180u 141u 15u "$(HOXI_CUSTOM_COLLAPSED)"
    Pop $CustomToggleBtn
    ${NSD_AddStyle} $CustomToggleBtn ${SS_CENTER}|${SS_CENTERIMAGE}|${SS_NOTIFY}
    ${NSD_RemoveExStyle} $CustomToggleBtn ${WS_EX_TRANSPARENT}
    SendMessage $CustomToggleBtn ${WM_SETFONT} $SubtitleFont 1
    SetCtlColors $CustomToggleBtn 0x64748B 0xFFFFFF
    ${NSD_OnClick} $CustomToggleBtn HoxiOnToggleCustomOptions

    # Offscreen default button so pressing Enter installs with zero visible focus border
    ${NSD_CreateButton} 9999 9999 1 1 ""
    Pop $HiddenDefaultBtn
    ${NSD_AddStyle} $HiddenDefaultBtn ${BS_DEFPUSHBUTTON}
    ${NSD_OnClick} $HiddenDefaultBtn HoxiOnClickInstallNow

    # Collapsible custom options drawer (revealed smoothly via DPI-exact window growth)
    ${NSD_CreateBitmap} 22u 204u 287u 2u ""
    Pop $DividerCtrl
    !insertmacro hoxi.setSmoothBitmap "" $DividerCtrl "$PLUGINSDIR\divider.bmp" $DividerBmp
    ShowWindow $DividerCtrl ${SW_HIDE}

    ${NSD_CreateLabel} 22u 213u 120u 12u "$(HOXI_OPT_DIR_LABEL)"
    Pop $DirLabel
    SendMessage $DirLabel ${WM_SETFONT} $SubtitleFont 1
    SetCtlColors $DirLabel 0x64748B 0xFFFFFF
    ShowWindow $DirLabel ${SW_HIDE}

    # Borderless EDIT inset cleanly inside soft rounded input_box.bmp
    nsDialogs::CreateControl EDIT ${DEFAULT_STYLES}|${WS_TABSTOP}|${ES_AUTOHSCROLL} 0 30u 234u 212u 12u "$INSTDIR"
    Pop $DirEdit
    SendMessage $DirEdit ${WM_SETFONT} $SubtitleFont 1
    SetCtlColors $DirEdit 0x0F172A 0xF8FAFC
    ShowWindow $DirEdit ${SW_HIDE}

    ${NSD_CreateBitmap} 22u 229u 228u 22u ""
    Pop $DirBoxBg
    !insertmacro hoxi.setSmoothBitmap "" $DirBoxBg "$PLUGINSDIR\input_box.bmp" $InputBoxBmp
    ${NSD_OnClick} $DirBoxBg HoxiOnClickDirBox
    ShowWindow $DirBoxBg ${SW_HIDE}
    !insertmacro hoxi.bringToFront $DirEdit

    # Secondary rounded "Browse..." button: front ClearType label + soft slate pill behind
    ${NSD_CreateLabel} 259u 233u 46u 14u "$(HOXI_BROWSE_BTN)"
    Pop $BrowseBtnLabel
    ${NSD_AddStyle} $BrowseBtnLabel ${SS_CENTER}|${SS_CENTERIMAGE}|${SS_NOTIFY}
    ${NSD_RemoveExStyle} $BrowseBtnLabel ${WS_EX_TRANSPARENT}
    SendMessage $BrowseBtnLabel ${WM_SETFONT} $SubtitleFont 1
    SetCtlColors $BrowseBtnLabel 0x334155 0xF1F5F9
    ${NSD_OnClick} $BrowseBtnLabel HoxiOnClickBrowseDir
    ShowWindow $BrowseBtnLabel ${SW_HIDE}

    ${NSD_CreateBitmap} 255u 229u 54u 22u ""
    Pop $BrowseBtnBg
    !insertmacro hoxi.setSmoothBitmap "" $BrowseBtnBg "$PLUGINSDIR\btn_secondary.bmp" $SecondaryBtnBmp
    ${NSD_OnClick} $BrowseBtnBg HoxiOnClickBrowseDir
    ShowWindow $BrowseBtnBg ${SW_HIDE}
    !insertmacro hoxi.bringToFront $BrowseBtnLabel

    # Custom anti-aliased Hoxi-blue rounded checkboxes (eliminates black-line Win10 squares)
    ${NSD_CreateBitmap} 22u 262u 10u 10u ""
    Pop $DesktopCheckIcon
    ${If} $CreateDesktopShortcut == "${BST_CHECKED}"
        !insertmacro hoxi.setSmoothBitmap "" $DesktopCheckIcon "$PLUGINSDIR\chk_on.bmp" $DesktopCheckBmp
    ${Else}
        !insertmacro hoxi.setSmoothBitmap "" $DesktopCheckIcon "$PLUGINSDIR\chk_off.bmp" $DesktopCheckBmp
    ${EndIf}
    ${NSD_OnClick} $DesktopCheckIcon HoxiOnToggleDesktopShortcut
    ShowWindow $DesktopCheckIcon ${SW_HIDE}

    ${NSD_CreateLabel} 36u 261u 108u 12u "$(HOXI_OPT_DESKTOP)"
    Pop $DesktopCheckLabel
    ${NSD_AddStyle} $DesktopCheckLabel ${SS_CENTERIMAGE}|${SS_NOTIFY}
    ${NSD_RemoveExStyle} $DesktopCheckLabel ${WS_EX_TRANSPARENT}
    SendMessage $DesktopCheckLabel ${WM_SETFONT} $SubtitleFont 1
    SetCtlColors $DesktopCheckLabel 0x475569 0xFFFFFF
    ${NSD_OnClick} $DesktopCheckLabel HoxiOnToggleDesktopShortcut
    ShowWindow $DesktopCheckLabel ${SW_HIDE}

    ${NSD_CreateBitmap} 150u 262u 10u 10u ""
    Pop $AddPathCheckIcon
    ${If} $AddToUserPath == "${BST_CHECKED}"
        !insertmacro hoxi.setSmoothBitmap "" $AddPathCheckIcon "$PLUGINSDIR\chk_on.bmp" $AddPathCheckBmp
    ${Else}
        !insertmacro hoxi.setSmoothBitmap "" $AddPathCheckIcon "$PLUGINSDIR\chk_off.bmp" $AddPathCheckBmp
    ${EndIf}
    ${NSD_OnClick} $AddPathCheckIcon HoxiOnToggleAddPath
    ShowWindow $AddPathCheckIcon ${SW_HIDE}

    ${NSD_CreateLabel} 164u 261u 152u 12u "$(HOXI_OPT_PATH)"
    Pop $AddPathCheckLabel
    ${NSD_AddStyle} $AddPathCheckLabel ${SS_CENTERIMAGE}|${SS_NOTIFY}
    ${NSD_RemoveExStyle} $AddPathCheckLabel ${WS_EX_TRANSPARENT}
    SendMessage $AddPathCheckLabel ${WM_SETFONT} $SubtitleFont 1
    SetCtlColors $AddPathCheckLabel 0x475569 0xFFFFFF
    ${NSD_OnClick} $AddPathCheckLabel HoxiOnToggleAddPath
    ShowWindow $AddPathCheckLabel ${SW_HIDE}

    ${NSD_SetFocus} $HiddenDefaultBtn
    nsDialogs::Show

    ${NSD_FreeImage} $BannerBmp
    ${NSD_FreeImage} $PrimaryBtnBmp
    ${NSD_FreeImage} $DividerBmp
    ${NSD_FreeImage} $InputBoxBmp
    ${NSD_FreeImage} $SecondaryBtnBmp
    ${NSD_FreeImage} $DesktopCheckBmp
    ${NSD_FreeImage} $AddPathCheckBmp
FunctionEnd

Function HoxiOnToggleCustomOptions
    Pop $0
    ${If} $CustomExpanded == "0"
        StrCpy $CustomExpanded "1"
        IntOp $1 $BaseWinH + $ExpandDeltaPx
        IntOp $2 $BaseClientH + $ExpandDeltaPx
        System::Call 'user32::SetWindowPos(p $HWNDPARENT, p 0, i 0, i 0, i $BaseWinW, i $1, i 0x0016)'
        System::Call 'user32::MoveWindow(p $Dialog, i 0, i 0, i $BaseClientW, i $2, i 1)'
        ${NSD_SetText} $CustomToggleBtn "$(HOXI_CUSTOM_EXPANDED)"
        SetCtlColors $CustomToggleBtn 0x2563EB 0xFFFFFF
        System::Call 'user32::InvalidateRect(p $CustomToggleBtn, p 0, i 1)'
        ShowWindow $DividerCtrl ${SW_SHOW}
        ShowWindow $DirLabel ${SW_SHOW}
        ShowWindow $DirBoxBg ${SW_SHOW}
        ShowWindow $DirEdit ${SW_SHOW}
        ShowWindow $BrowseBtnBg ${SW_SHOW}
        ShowWindow $BrowseBtnLabel ${SW_SHOW}
        ShowWindow $DesktopCheckIcon ${SW_SHOW}
        ShowWindow $DesktopCheckLabel ${SW_SHOW}
        ShowWindow $AddPathCheckIcon ${SW_SHOW}
        ShowWindow $AddPathCheckLabel ${SW_SHOW}
        !insertmacro hoxi.bringToFront $DirEdit
        !insertmacro hoxi.bringToFront $BrowseBtnLabel
    ${Else}
        StrCpy $CustomExpanded "0"
        ShowWindow $DividerCtrl ${SW_HIDE}
        ShowWindow $DirLabel ${SW_HIDE}
        ShowWindow $DirEdit ${SW_HIDE}
        ShowWindow $DirBoxBg ${SW_HIDE}
        ShowWindow $BrowseBtnLabel ${SW_HIDE}
        ShowWindow $BrowseBtnBg ${SW_HIDE}
        ShowWindow $DesktopCheckIcon ${SW_HIDE}
        ShowWindow $DesktopCheckLabel ${SW_HIDE}
        ShowWindow $AddPathCheckIcon ${SW_HIDE}
        ShowWindow $AddPathCheckLabel ${SW_HIDE}
        ${NSD_SetText} $CustomToggleBtn "$(HOXI_CUSTOM_COLLAPSED)"
        SetCtlColors $CustomToggleBtn 0x64748B 0xFFFFFF
        System::Call 'user32::InvalidateRect(p $CustomToggleBtn, p 0, i 1)'
        System::Call 'user32::MoveWindow(p $Dialog, i 0, i 0, i $BaseClientW, i $BaseClientH, i 1)'
        !insertmacro hoxi.restoreCompactWindow
    ${EndIf}
FunctionEnd

Function HoxiOnToggleDesktopShortcut
    Pop $0
    StrCpy $1 $DesktopCheckBmp
    ${If} $CreateDesktopShortcut == "${BST_CHECKED}"
        StrCpy $CreateDesktopShortcut "${BST_UNCHECKED}"
        !insertmacro hoxi.setSmoothBitmap "" $DesktopCheckIcon "$PLUGINSDIR\chk_off.bmp" $DesktopCheckBmp
    ${Else}
        StrCpy $CreateDesktopShortcut "${BST_CHECKED}"
        !insertmacro hoxi.setSmoothBitmap "" $DesktopCheckIcon "$PLUGINSDIR\chk_on.bmp" $DesktopCheckBmp
    ${EndIf}
    ${NSD_FreeImage} $1
FunctionEnd

Function HoxiOnToggleAddPath
    Pop $0
    StrCpy $1 $AddPathCheckBmp
    ${If} $AddToUserPath == "${BST_CHECKED}"
        StrCpy $AddToUserPath "${BST_UNCHECKED}"
        !insertmacro hoxi.setSmoothBitmap "" $AddPathCheckIcon "$PLUGINSDIR\chk_off.bmp" $AddPathCheckBmp
    ${Else}
        StrCpy $AddToUserPath "${BST_CHECKED}"
        !insertmacro hoxi.setSmoothBitmap "" $AddPathCheckIcon "$PLUGINSDIR\chk_on.bmp" $AddPathCheckBmp
    ${EndIf}
    ${NSD_FreeImage} $1
FunctionEnd

Function HoxiOnClickDirBox
    Pop $0
    ${NSD_SetFocus} $DirEdit
FunctionEnd

Function HoxiOnClickBrowseDir
    Pop $0
    ${NSD_GetText} $DirEdit $1
    nsDialogs::SelectFolderDialog "$(HOXI_BROWSE_TITLE)" "$1"
    Pop $2
    ${If} $2 != "error"
    ${AndIf} $2 != ""
        ${NSD_SetText} $DirEdit "$2"
    ${EndIf}
FunctionEnd

Function HoxiOnClickInstallNow
    Pop $0
    ${NSD_GetText} $DirEdit $INSTDIR
    # Trigger standard Next navigation to advance directly into the progress page
    SendMessage $HWNDPARENT ${WM_COMMAND} 1 0
FunctionEnd

Function HoxiQuickInstallPageLeave
    ${NSD_GetText} $DirEdit $INSTDIR
    ${If} $CustomExpanded == "1"
        StrCpy $CustomExpanded "0"
        !insertmacro hoxi.restoreCompactWindow
    ${EndIf}
FunctionEnd

Function HoxiInstFilesPageShow
    !insertmacro hoxi.styleInstFilesPage "" "$(HOXI_INSTALLING_TITLE)" "$(HOXI_INSTALLING_SUBTITLE)"
FunctionEnd

Function HoxiInstFilesPageLeave
    ${NSD_FreeImage} $InstBannerBmp
    StrCpy $InstBannerBmp 0
FunctionEnd

Function un.HoxiInstFilesPageShow
    !insertmacro hoxi.styleInstFilesPage "un." "$(HOXI_UNINSTALLING_TITLE)" "$(HOXI_UNINSTALLING_SUBTITLE)"
FunctionEnd

Function un.HoxiInstFilesPageLeave
    ${NSD_FreeImage} $InstBannerBmp
    StrCpy $InstBannerBmp 0
FunctionEnd

Function HoxiFinishPageCreate
    !insertmacro hoxi.hideStandardWizardFooter
    !insertmacro hoxi.restoreCompactWindow

    nsDialogs::Create 1044
    Pop $Dialog
    ${If} $Dialog == error
        Abort
    ${EndIf}
    ${If} $BaseClientW > 0
    ${AndIf} $BaseClientH > 0
        System::Call 'user32::MoveWindow(p $Dialog, i 0, i 0, i $BaseClientW, i $BaseClientH, i 0)'
    ${EndIf}
    SetCtlColors $Dialog 0x1E293B 0xFFFFFF
    SetCtlColors $HWNDPARENT 0x1E293B 0xFFFFFF

    ${NSD_CreateBitmap} 0u 0u 100% 92u ""
    Pop $BannerCtrl
    !insertmacro hoxi.setSmoothBitmap "" $BannerCtrl "$PLUGINSDIR\banner.bmp" $BannerBmp

    ${NSD_CreateLabel} 0u 96u 100% 18u "$(HOXI_FINISH_TITLE)"
    Pop $TitleLabel
    ${NSD_AddStyle} $TitleLabel ${SS_CENTER}
    SendMessage $TitleLabel ${WM_SETFONT} $TitleFont 1
    SetCtlColors $TitleLabel 0x0F172A 0xFFFFFF

    ${NSD_CreateLabel} 0u 117u 100% 14u "$(HOXI_FINISH_SUBTITLE)"
    Pop $SubtitleLabel
    ${NSD_AddStyle} $SubtitleLabel ${SS_CENTER}
    SendMessage $SubtitleLabel ${WM_SETFONT} $SubtitleFont 1
    SetCtlColors $SubtitleLabel 0x64748B 0xFFFFFF

    # Primary "Launch Hoxi" CTA: front ClearType white label + anti-aliased blue pill behind
    ${NSD_CreateLabel} 107u 146u 117u 19u "$(HOXI_LAUNCH_NOW)"
    Pop $LaunchBtnLabel
    ${NSD_AddStyle} $LaunchBtnLabel ${SS_CENTER}|${SS_CENTERIMAGE}|${SS_NOTIFY}
    ${NSD_RemoveExStyle} $LaunchBtnLabel ${WS_EX_TRANSPARENT}
    SendMessage $LaunchBtnLabel ${WM_SETFONT} $BtnFont 1
    SetCtlColors $LaunchBtnLabel 0xFFFFFF 0x2563EB
    ${NSD_OnClick} $LaunchBtnLabel HoxiOnClickLaunchNow

    ${NSD_CreateBitmap} 87u 139u 157u 40u ""
    Pop $LaunchBtnBg
    !insertmacro hoxi.setSmoothBitmap "" $LaunchBtnBg "$PLUGINSDIR\btn_primary.bmp" $PrimaryBtnBmp
    ${NSD_OnClick} $LaunchBtnBg HoxiOnClickLaunchNow
    !insertmacro hoxi.bringToFront $LaunchBtnLabel

    # Quiet borderless close action below the primary CTA
    ${NSD_CreateLabel} 95u 186u 141u 15u "$(HOXI_CLOSE_NOW)"
    Pop $CloseFinishBtn
    ${NSD_AddStyle} $CloseFinishBtn ${SS_CENTER}|${SS_CENTERIMAGE}|${SS_NOTIFY}
    ${NSD_RemoveExStyle} $CloseFinishBtn ${WS_EX_TRANSPARENT}
    SendMessage $CloseFinishBtn ${WM_SETFONT} $SubtitleFont 1
    SetCtlColors $CloseFinishBtn 0x94A3B8 0xFFFFFF
    ${NSD_OnClick} $CloseFinishBtn HoxiOnClickCloseFinish

    # Offscreen default button so pressing Enter launches Hoxi with zero visible focus border
    ${NSD_CreateButton} 9999 9999 1 1 ""
    Pop $HiddenDefaultBtn
    ${NSD_AddStyle} $HiddenDefaultBtn ${BS_DEFPUSHBUTTON}
    ${NSD_OnClick} $HiddenDefaultBtn HoxiOnClickLaunchNow

    ${NSD_SetFocus} $HiddenDefaultBtn
    nsDialogs::Show

    ${NSD_FreeImage} $BannerBmp
    ${NSD_FreeImage} $PrimaryBtnBmp
FunctionEnd

Function HoxiOnClickLaunchNow
    Pop $0
!ifdef ARG_HOXI_CHANNEL_APP_ID
  !ifdef ARG_HOXI_CHANNEL_APP_TAB
    ExecShell "" "$INSTDIR\${PRODUCT_EXECUTABLE}" '--app "${ARG_HOXI_CHANNEL_APP_ID}" --app-tab "${ARG_HOXI_CHANNEL_APP_TAB}"'
  !else
    ExecShell "" "$INSTDIR\${PRODUCT_EXECUTABLE}" '--app "${ARG_HOXI_CHANNEL_APP_ID}"'
  !endif
!else
    ExecShell "" "$INSTDIR\${PRODUCT_EXECUTABLE}"
!endif
    SendMessage $HWNDPARENT ${WM_COMMAND} 1 0
FunctionEnd

Function HoxiOnClickCloseFinish
    Pop $0
    SendMessage $HWNDPARENT ${WM_COMMAND} 1 0
FunctionEnd

Function HoxiFinishPageLeave
FunctionEnd

# Stop Hoxi.exe, opencode.exe and sqlite3.exe that run from $INSTDIR and wait
# for them to exit. Killing Hoxi.exe alone leaves its `opencode serve` child
# running, which keeps $INSTDIR\opencode.exe locked: the uninstaller then
# cannot remove it and the next install cannot overwrite it. Matching is by
# full path in $INSTDIR, never by name, so opencode.exe installed elsewhere
# by the user is left alone. Hoxi.exe goes first so it cannot respawn
# opencode; a few rounds cover a respawn that slips in anyway.
!macro hoxi.stopInstalledProcesses
    Push $0
    InitPluginsDir
    FileOpen $0 "$PLUGINSDIR\hoxi-stop.ps1" w
    FileWrite $0 "param([string]$$Dir)$\r$\n"
    FileWrite $0 "$$ErrorActionPreference = 'SilentlyContinue'$\r$\n"
    FileWrite $0 "if (-not $$Dir) { exit 0 }$\r$\n"
    FileWrite $0 "$$root = [IO.Path]::GetFullPath($$Dir).TrimEnd('\')$\r$\n"
    FileWrite $0 "$$names = @('${PRODUCT_EXECUTABLE}', 'opencode.exe', 'sqlite3.exe')$\r$\n"
    FileWrite $0 "for ($$i = 0; $$i -lt 5; $$i++) {$\r$\n"
    FileWrite $0 "  $$procs = @(Get-CimInstance Win32_Process | Where-Object { $$_.ExecutablePath -and ($$names -contains [IO.Path]::GetFileName($$_.ExecutablePath)) -and ([IO.Path]::GetDirectoryName($$_.ExecutablePath) -ieq $$root) } | Sort-Object { [IO.Path]::GetFileName($$_.ExecutablePath) -ine '${PRODUCT_EXECUTABLE}' })$\r$\n"
    FileWrite $0 "  if ($$procs.Count -eq 0) { exit 0 }$\r$\n"
    FileWrite $0 "  foreach ($$p in $$procs) { Write-Output ('Stopping ' + $$p.ExecutablePath + ' (PID ' + $$p.ProcessId + ')'); Stop-Process -Id $$p.ProcessId -Force }$\r$\n"
    FileWrite $0 "  Wait-Process -Id @($$procs | ForEach-Object { $$_.ProcessId }) -Timeout 10$\r$\n"
    FileWrite $0 "}$\r$\n"
    FileClose $0
    nsExec::ExecToLog '"$SYSDIR\WindowsPowerShell\v1.0\powershell.exe" -NoProfile -NonInteractive -ExecutionPolicy Bypass -File "$PLUGINSDIR\hoxi-stop.ps1" "$INSTDIR"'
    Pop $0
    Pop $0
!macroend

!macro hoxi.addInstallDirToUserPath
    Push $0
    InitPluginsDir
    FileOpen $0 "$PLUGINSDIR\hoxi-path.ps1" w
    FileWrite $0 "param([string]$$Dir)$\r$\n"
    FileWrite $0 "$$ErrorActionPreference = 'SilentlyContinue'$\r$\n"
    FileWrite $0 "if (-not $$Dir) { exit 0 }$\r$\n"
    FileWrite $0 "$$norm = $$Dir.Trim().TrimEnd('\')$\r$\n"
    FileWrite $0 "$$cur = [Environment]::GetEnvironmentVariable('Path', 'User')$\r$\n"
    FileWrite $0 "$$parts = if ([string]::IsNullOrWhiteSpace($$cur)) { @() } else { $$cur -split ';' }$\r$\n"
    FileWrite $0 "foreach ($$p in $$parts) { if ($$p.Trim().TrimEnd('\') -ieq $$norm) { exit 0 } }$\r$\n"
    FileWrite $0 "$$next = if ([string]::IsNullOrWhiteSpace($$cur)) { $$Dir } else { $$cur.TrimEnd(';') + ';' + $$Dir }$\r$\n"
    FileWrite $0 "[Environment]::SetEnvironmentVariable('Path', $$next, 'User')$\r$\n"
    FileClose $0
    nsExec::ExecToLog '"$SYSDIR\WindowsPowerShell\v1.0\powershell.exe" -NoProfile -NonInteractive -ExecutionPolicy Bypass -File "$PLUGINSDIR\hoxi-path.ps1" "$INSTDIR"'
    Pop $0
    Pop $0
!macroend

!macro hoxi.applyRuntimePresetApp
    Push $0
    InitPluginsDir
    File "/oname=$PLUGINSDIR\hoxi-preset.ps1" "hoxi-preset.ps1"
    FileOpen $0 "$PLUGINSDIR\hoxi-cmdline.txt" w
    FileWrite $0 "$CMDLINE"
    FileClose $0
    nsExec::ExecToLog '"$SYSDIR\WindowsPowerShell\v1.0\powershell.exe" -NoProfile -NonInteractive -ExecutionPolicy Bypass -File "$PLUGINSDIR\hoxi-preset.ps1" -ExePath "$EXEPATH" -WorkDir "$PROFILE\.hoxi\work" -CmdLineFile "$PLUGINSDIR\hoxi-cmdline.txt"'
    Delete "$PLUGINSDIR\hoxi-cmdline.txt"
    Pop $0
    Pop $0
!macroend

Section
    SetAutoClose true
    !insertmacro wails.setShellContext

    !insertmacro wails.webview2runtime

    SetOutPath $INSTDIR

    # Stop any running Hoxi instance and the opencode / sqlite3 sidecars it
    # started from $INSTDIR before replacing binaries
    nsExec::ExecToLog 'taskkill /F /IM "${PRODUCT_EXECUTABLE}"'
    !insertmacro hoxi.stopInstalledProcesses

    !insertmacro wails.files
    !ifdef ARG_HOXI_OPENCODE_BINARY
        File "/oname=opencode.exe" "${ARG_HOXI_OPENCODE_BINARY}"
    !else
        Delete "$INSTDIR\opencode.exe"
    !endif
    !ifdef ARG_HOXI_SQLITE_BINARY
        File "/oname=sqlite3.exe" "${ARG_HOXI_SQLITE_BINARY}"
    !else
        Delete "$INSTDIR\sqlite3.exe"
    !endif
    File /nonfatal "..\..\..\LICENSE"
    File /nonfatal "..\..\..\NOTICE"
    File /nonfatal "..\..\..\THIRD_PARTY_NOTICES.md"

    CreateShortcut "$SMPROGRAMS\${INFO_PRODUCTNAME}.lnk" "$INSTDIR\${PRODUCT_EXECUTABLE}"
    ${If} $CreateDesktopShortcut == "${BST_CHECKED}"
        CreateShortCut "$DESKTOP\${INFO_PRODUCTNAME}.lnk" "$INSTDIR\${PRODUCT_EXECUTABLE}"
    ${EndIf}
!ifdef ARG_HOXI_CHANNEL_SEED_FILE
    CreateDirectory "$PROFILE\.hoxi\work"
    SetOutPath "$PROFILE\.hoxi\work"
    File "/oname=channel-seed.json" "${ARG_HOXI_CHANNEL_SEED_FILE}"
  !ifdef ARG_HOXI_CHANNEL_ARCHIVE_FILE
    CreateDirectory "$PROFILE\.hoxi\work\seed"
    SetOutPath "$PROFILE\.hoxi\work\seed"
    File "/oname=${ARG_HOXI_CHANNEL_ARCHIVE_NAME}" "${ARG_HOXI_CHANNEL_ARCHIVE_FILE}"
  !endif
    SetOutPath $INSTDIR
!else
    !insertmacro hoxi.applyRuntimePresetApp
!endif
!ifdef ARG_HOXI_CHANNEL_APP_ID
  !ifndef ARG_HOXI_CHANNEL_APP_NAME
    !define ARG_HOXI_CHANNEL_APP_NAME "${ARG_HOXI_CHANNEL_APP_ID}"
  !endif
  !ifdef ARG_HOXI_CHANNEL_ICON_FILE
    File "/oname=channel-${ARG_HOXI_CHANNEL_APP_ID}.ico" "${ARG_HOXI_CHANNEL_ICON_FILE}"
    !define HOXI_CHANNEL_SHORTCUT_ICON "$INSTDIR\channel-${ARG_HOXI_CHANNEL_APP_ID}.ico"
  !else
    !define HOXI_CHANNEL_SHORTCUT_ICON "$INSTDIR\${PRODUCT_EXECUTABLE}"
  !endif
  !ifdef ARG_HOXI_CHANNEL_APP_TAB
    CreateShortcut "$SMPROGRAMS\${ARG_HOXI_CHANNEL_APP_NAME}.lnk" "$INSTDIR\${PRODUCT_EXECUTABLE}" '--app "${ARG_HOXI_CHANNEL_APP_ID}" --app-tab "${ARG_HOXI_CHANNEL_APP_TAB}"' "${HOXI_CHANNEL_SHORTCUT_ICON}" 0
    ${If} $CreateDesktopShortcut == "${BST_CHECKED}"
        CreateShortCut "$DESKTOP\${ARG_HOXI_CHANNEL_APP_NAME}.lnk" "$INSTDIR\${PRODUCT_EXECUTABLE}" '--app "${ARG_HOXI_CHANNEL_APP_ID}" --app-tab "${ARG_HOXI_CHANNEL_APP_TAB}"' "${HOXI_CHANNEL_SHORTCUT_ICON}" 0
    ${EndIf}
  !else
    CreateShortcut "$SMPROGRAMS\${ARG_HOXI_CHANNEL_APP_NAME}.lnk" "$INSTDIR\${PRODUCT_EXECUTABLE}" '--app "${ARG_HOXI_CHANNEL_APP_ID}"' "${HOXI_CHANNEL_SHORTCUT_ICON}" 0
    ${If} $CreateDesktopShortcut == "${BST_CHECKED}"
        CreateShortCut "$DESKTOP\${ARG_HOXI_CHANNEL_APP_NAME}.lnk" "$INSTDIR\${PRODUCT_EXECUTABLE}" '--app "${ARG_HOXI_CHANNEL_APP_ID}"' "${HOXI_CHANNEL_SHORTCUT_ICON}" 0
    ${EndIf}
  !endif
!endif
    ${If} $AddToUserPath == "${BST_CHECKED}"
        !insertmacro hoxi.addInstallDirToUserPath
    ${EndIf}

    !insertmacro wails.associateFiles
    # Wails v2's protocol macro quotes %1 but not the executable path.
    WriteRegStr SHCTX "Software\Classes\hoxi" "" "URL:Hoxi Protocol"
    WriteRegStr SHCTX "Software\Classes\hoxi" "URL Protocol" ""
    WriteRegStr SHCTX "Software\Classes\hoxi\DefaultIcon" "" '"$INSTDIR\${PRODUCT_EXECUTABLE}",0'
    WriteRegStr SHCTX "Software\Classes\hoxi\shell\open\command" "" '"$INSTDIR\${PRODUCT_EXECUTABLE}" "%1"'
    WriteRegStr SHCTX "Software\Classes\AppUserModelId\Hoxi" "DisplayName" "${INFO_PRODUCTNAME}"

    !insertmacro wails.writeUninstaller
SectionEnd

Section "uninstall"
    SetAutoClose true
    !insertmacro wails.setShellContext

    nsExec::ExecToLog 'taskkill /F /IM "${PRODUCT_EXECUTABLE}"'
    !insertmacro hoxi.stopInstalledProcesses

    RMDir /r "$AppData\${PRODUCT_EXECUTABLE}"
    RMDir /r $INSTDIR

    Delete "$SMPROGRAMS\${INFO_PRODUCTNAME}.lnk"
    Delete "$DESKTOP\${INFO_PRODUCTNAME}.lnk"

    !insertmacro wails.unassociateFiles
    DeleteRegKey SHCTX "Software\Classes\hoxi"
    DeleteRegKey SHCTX "Software\Classes\AppUserModelId\Hoxi"

    !insertmacro wails.deleteUninstaller
SectionEnd
