; Double-clicking the installer shows no wizard and no setup window, but the
; app's own small window (src/finish_update.rs): this unpacks the app's exe,
; which starts the installer once more without a window (/S) and opens the app.
; Where that cannot work, Tauri's installer goes on by itself: without
; questions (/P), opening the app at the end (/R).
;
; Called before the first window is shown, and not at all with /S.
!define MUI_CUSTOMFUNCTION_GUIINIT AmadeusWithoutQuestions

; This file is read before the installer's own names are defined. The macro
; below is used after them, so the function is written there.
!macroundef MUI_RESERVEFILE_LANGDLL
!macro MUI_RESERVEFILE_LANGDLL
  ReserveFile /plugin LangDLL.dll

  Function AmadeusWithoutQuestions
    ${If} $PassiveMode = 1
      Return
    ${EndIf}

    ; The window needs WebView2. Windows 11 has it; the installer can bring it.
    ${If} ${RunningX64}
      ReadRegStr $0 HKLM "SOFTWARE\WOW6432Node\Microsoft\EdgeUpdate\Clients\${WEBVIEW2APPGUID}" "pv"
    ${Else}
      ReadRegStr $0 HKLM "SOFTWARE\Microsoft\EdgeUpdate\Clients\${WEBVIEW2APPGUID}" "pv"
    ${EndIf}
    ${If} $0 == ""
      ReadRegStr $0 HKCU "SOFTWARE\Microsoft\EdgeUpdate\Clients\${WEBVIEW2APPGUID}" "pv"
    ${EndIf}

    ${If} $0 != ""
      InitPluginsDir
      ; Another name than the app's: the installer ends every program that has that one.
      File "/oname=$PLUGINSDIR\amadeus-install.exe" "${MAINBINARYSRCPATH}"
      StrCpy $1 "en"
      ${If} $LANGUAGE = 1055
        StrCpy $1 "tr"
      ${EndIf}
      ClearErrors
      ExecWait '"$PLUGINSDIR\amadeus-install.exe" --install "$EXEPATH" "$INSTDIR\${MAINBINARYNAME}.exe" $1' $0
      ${IfNot} ${Errors}
      ${AndIf} $0 = 0
        Quit
      ${EndIf}
    ${EndIf}

    ${If} ${FileExists} "$INSTDIR\${MAINBINARYNAME}.exe"
      ; Replaced in place; its shortcuts stay as they are.
      Exec '"$EXEPATH" /P /R /UPDATE'
    ${Else}
      Exec '"$EXEPATH" /P /R'
    ${EndIf}
    Quit
  FunctionEnd
!macroend

; The app's own entry for its notifications (src/notifications.rs).
!macro NSIS_HOOK_POSTUNINSTALL
  ${If} $UpdateMode <> 1
    DeleteRegKey HKCU "Software\Classes\AppUserModelId\${BUNDLEID}"
  ${EndIf}
!macroend
