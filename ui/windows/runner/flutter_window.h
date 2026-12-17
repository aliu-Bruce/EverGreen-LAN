#ifndef RUNNER_FLUTTER_WINDOW_H_
#define RUNNER_FLUTTER_WINDOW_H_

#include <flutter/dart_project.h>
#include <flutter/flutter_view_controller.h>
#include <flutter/method_channel.h>
#include <flutter/standard_method_codec.h>

#include <shellapi.h>

#include <memory>
#include <string>

#include "win32_window.h"

// A window that does nothing but host a Flutter view.
class FlutterWindow : public Win32Window {
 public:
  // Creates a new FlutterWindow hosting a Flutter view running |project|.
  explicit FlutterWindow(const flutter::DartProject& project);
  virtual ~FlutterWindow();

 protected:
  // Win32Window:
  bool OnCreate() override;
  void OnDestroy() override;
  LRESULT MessageHandler(HWND window, UINT const message, WPARAM const wparam,
                         LPARAM const lparam) noexcept override;

 private:
  // Registers the native channel used by the custom title bar; window
  // buttons, dragging and resizing are all initiated from the Dart side.
  void SetupWindowChannel();

  // Tray icon lifecycle: created lazily when the window hides to tray.
  void EnsureTrayIcon();
  void RemoveTrayIcon();
  void ShowBalloon(const std::string& title, const std::string& body);
  bool HideToTray();
  void RestoreFromTray();
  void ShowTrayMenu();
  void NotifyVisibility(bool hidden);
  void HandleDropFiles(HDROP drop);

  // The project to run.
  flutter::DartProject project_;

  // The Flutter instance hosted by this window.
  std::unique_ptr<flutter::FlutterViewController> flutter_controller_;

  // eglan/window channel; released together with, and before, the engine.
  std::unique_ptr<flutter::MethodChannel<flutter::EncodableValue>> window_channel_;

  NOTIFYICONDATAW tray_data_{};
  bool tray_added_ = false;
  bool close_to_tray_ = true;
  bool force_quit_ = false;
  // Tray menu labels pushed from Dart (localized); English defaults until then.
  std::wstring tray_show_label_ = L"Show window";
  std::wstring tray_quit_label_ = L"Quit EverGreen LAN";
};

#endif  // RUNNER_FLUTTER_WINDOW_H_
