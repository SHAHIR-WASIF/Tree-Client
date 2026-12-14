; Tree Client per-user installer (NSIS 3.x, MUI2).
; Build (from the project root, makensis on PATH):
;   makensis installer\TreeClient.nsi                  ; uses the default version
;   makensis /DVERSION=3.1.0 installer\TreeClient.nsi  ; what the release workflow does
; Output: TreeClient-Setup-<version>.exe in the project root.
; Installs the exe + assets\ to %LOCALAPPDATA%\Programs\Tree Client, with
; Start Menu + Desktop shortcuts and a standard uninstall entry. User data
; (%APPDATA%\tree-client and the configured data root) is never touched.

Unicode true
!include "MUI2.nsh"

; The release workflow overrides this with /DVERSION=<tag without the v>.
!ifndef VERSION
  !define VERSION "3.0.0"
!endif

Name "Tree Client"
OutFile "TreeClient-Setup-${VERSION}.exe"
InstallDir "$LOCALAPPDATA\Programs\Tree Client"
InstallDirRegKey HKCU "Software\TreeClient" "InstallDir"
RequestExecutionLevel user
SetCompressor /SOLID lzma

VIProductVersion "${VERSION}.0"
VIAddVersionKey "ProductName" "Tree Client"
VIAddVersionKey "FileDescription" "Tree Client Setup"
VIAddVersionKey "FileVersion" "${VERSION}.0"
VIAddVersionKey "ProductVersion" "${VERSION}"
VIAddVersionKey "CompanyName" "Tree"
VIAddVersionKey "LegalCopyright" "Tree Client"

!define MUI_ABORTWARNING
!define MUI_ICON "..\assets\icon.ico"
!define MUI_UNICON "..\assets\icon.ico"
!define MUI_FINISHPAGE_RUN "$INSTDIR\TreeClient.exe"
!define MUI_FINISHPAGE_RUN_TEXT "Launch Tree Client"

!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH

!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES

!insertmacro MUI_LANGUAGE "English"

Section "Tree Client" SecMain
  SectionIn RO
  SetOutPath "$INSTDIR"
  File "..\TreeClient.exe"

  SetOutPath "$INSTDIR\assets"
  File /r "..\assets\*.*"

  CreateDirectory "$SMPROGRAMS\Tree Client"
  CreateShortcut "$SMPROGRAMS\Tree Client\Tree Client.lnk" "$INSTDIR\TreeClient.exe" "" "$INSTDIR\assets\icon.ico" 0
  CreateShortcut "$DESKTOP\Tree Client.lnk" "$INSTDIR\TreeClient.exe" "" "$INSTDIR\assets\icon.ico" 0

  WriteRegStr HKCU "Software\TreeClient" "InstallDir" "$INSTDIR"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\TreeClient" "DisplayName" "Tree Client"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\TreeClient" "DisplayVersion" "${VERSION}"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\TreeClient" "Publisher" "Tree"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\TreeClient" "UninstallString" '"$INSTDIR\Uninstall.exe"'
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\TreeClient" "DisplayIcon" "$INSTDIR\assets\icon.ico"
  WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\TreeClient" "NoModify" 1
  WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\TreeClient" "NoRepair" 1
  WriteUninstaller "$INSTDIR\Uninstall.exe"
SectionEnd

Section "Uninstall"
  Delete "$DESKTOP\Tree Client.lnk"
  Delete "$SMPROGRAMS\Tree Client\Tree Client.lnk"
  RMDir "$SMPROGRAMS\Tree Client"
  Delete "$INSTDIR\TreeClient.exe"
  Delete "$INSTDIR\Uninstall.exe"
  RMDir /r "$INSTDIR\assets"
  RMDir "$INSTDIR"
  DeleteRegKey HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\TreeClient"
  DeleteRegKey HKCU "Software\TreeClient"
SectionEnd
