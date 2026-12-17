#include "flutter_window.h"

#include <dwmapi.h>
#include <flutter/encodable_value.h>

#include <optional>
#include <string>
#include <variant>
#include <vector>

#include "flutter/generated_plugin_registrant.h"
#include "resource.h"

namespace {

// Windows 11 border colour. Not in older SDK headers.
#ifndef DWMWA_BORDER_COLOR
#define DWMWA_BORDER_COLOR 34
#endif
// Windows 11 corner preference. Not in older SDK headers.
#ifndef DWMWA_WINDOW_CORNER_PREFERENCE
#define DWMWA_WINDOW_CORNER_PREFERENCE 33
#endif

// DWMWCP_ROUND / DWMWCP_DONOTROUND. Maximized windows stay square, matching
// stock Windows apps; the corner preference follows the Dart radius scale.
constexpr int kDwmCornerRound = 2;
constexpr int kDwmCornerNone = 1;

// Minimum window size in logical pixels. Handled before the Flutter embedder
// gets a chance to answer WM_GETMINMAXINFO, so the custom title bar's layout
// budget always holds.
constexpr int kMinWindowWidth = 960;
constexpr int kMinWindowHeight = 640;

// Tray icon callback message and menu commands.
constexpr UINT kTrayCallbackMessage = WM_APP + 1;
constexpr UINT_PTR kTrayIconId = 1;
constexpr UINT kTrayRestoreCmd = 1001;
constexpr UINT kTrayQuitCmd = 1002;

std::wstring Utf8ToWide(const std::string& utf8) {
  if (utf8.empty()) return L"";
  const int len = ::MultiByteToWideChar(CP_UTF8, 0, utf8.c_str(), -1, nullptr, 0);
  if (len <= 0) return L"";
  std::wstring out(static_cast<size_t>(len), L'\0');
  ::MultiByteToWideChar(CP_UTF8, 0, utf8.c_str(), -1, out.data(), len);
  out.resize(static_cast<size_t>(len - 1));
  return out;
}

std::string WideToUtf8(const wchar_t* wide) {
  if (wide == nullptr || wide[0] == L'\0') return "";
  const int len = ::WideCharToMultiByte(CP_UTF8, 0, wide, -1, nullptr, 0, nullptr, nullptr);
  if (len <= 0) return "";
  std::string out(static_cast<size_t>(len), '\0');
  ::WideCharToMultiByte(CP_UTF8, 0, wide, -1, out.data(), len, nullptr, nullptr);
  out.resize(static_cast<size_t>(len - 1));
  return out;
}

// Maps a resize edge name from the Dart side to a Win32 non-client hit test
// value, so the system runs its own native resize loop.
UINT EdgeHit(const std::string& edge) {
  if (edge == "n") return HTTOP;
  if (edge == "s") return HTBOTTOM;
  if (edge == "e") return HTRIGHT;
  if (edge == "w") return HTLEFT;
  if (edge == "ne") return HTTOPRIGHT;
  if (edge == "nw") return HTTOPLEFT;
  if (edge == "se") return HTBOTTOMRIGHT;
  if (edge == "sw") return HTBOTTOMLEFT;
  return HTNOWHERE;
}

}  // namespace

FlutterWindow::FlutterWindow(const flutter::DartProject& project)
    : project_(project) {}

FlutterWindow::~FlutterWindow() {}

// Native half of the custom title bar. The window has no system caption, so
// moving and resizing work by translating a mouse message into a non-client
// hit test and letting the system enter its native loop.
void FlutterWindow::SetupWindowChannel() {
  window_channel_ = std::make_unique<
      flutter::MethodChannel<flutter::EncodableValue>>(
      flutter_controller_->engine()->messenger(), "eglan/window",
      &flutter::StandardMethodCodec::GetInstance());

  window_channel_->SetMethodCallHandler(
      [this](const flutter::MethodCall<flutter::EncodableValue>& call,
             std::unique_ptr<flutter::MethodResult<flutter::EncodableValue>>
                 result) {
        const HWND hwnd = GetHandle();
        if (hwnd == nullptr) {
          result->Error("no_window", "window is gone");
          return;
        }
        const std::string& method = call.method_name();
        if (method == "minimize") {
          ::SendMessage(hwnd, WM_SYSCOMMAND, SC_MINIMIZE, 0);
          result->Success();
        } else if (method == "maximizeToggle") {
          ::SendMessage(hwnd, WM_SYSCOMMAND,
                        ::IsZoomed(hwnd) ? SC_RESTORE : SC_MAXIMIZE, 0);
          result->Success();
        } else if (method == "close") {
          ::PostMessage(hwnd, WM_CLOSE, 0, 0);
          result->Success();
        } else if (method == "setCloseToTray") {
          const auto* args = call.arguments();
          if (args != nullptr && std::holds_alternative<bool>(*args)) {
            close_to_tray_ = std::get<bool>(*args);
          }
          result->Success();
        } else if (method == "hideToTray") {
          // Only hide when the tray icon really exists; otherwise the window
          // would vanish with no way back. Dart falls back to a normal close.
          if (HideToTray()) {
            result->Success();
          } else {
            result->Error("tray_unavailable", "tray icon could not be added");
          }
        } else if (method == "showWindow") {
          RestoreFromTray();
          result->Success();
        } else if (method == "quit") {
          force_quit_ = true;
          RemoveTrayIcon();
          ::PostMessage(hwnd, WM_CLOSE, 0, 0);
          result->Success();
        } else if (method == "notify") {
          std::string title, body;
          const auto* args = call.arguments();
          if (args != nullptr && std::holds_alternative<flutter::EncodableMap>(*args)) {
            const auto& map = std::get<flutter::EncodableMap>(*args);
            const auto tit = map.find(flutter::EncodableValue("title"));
            const auto bod = map.find(flutter::EncodableValue("body"));
            if (tit != map.end() && std::holds_alternative<std::string>(tit->second)) {
              title = std::get<std::string>(tit->second);
            }
            if (bod != map.end() && std::holds_alternative<std::string>(bod->second)) {
              body = std::get<std::string>(bod->second);
            }
          }
          ShowBalloon(title, body);
          result->Success();
        } else if (method == "openUrl") {
          const auto* args = call.arguments();
          if (args == nullptr || !std::holds_alternative<std::string>(*args)) {
            result->Error("bad_url", "url missing");
            return;
          }
          const std::wstring url = Utf8ToWide(std::get<std::string>(*args));
          HINSTANCE fired = ::ShellExecuteW(hwnd, L"open", url.c_str(), nullptr,
                                            nullptr, SW_SHOWNORMAL);
          if (reinterpret_cast<INT_PTR>(fired) > 32) {
            result->Success();
          } else {
            result->Error("open_failed", "ShellExecuteW failed");
          }
        } else if (method == "setTrayLabels") {
          const auto* args = call.arguments();
          if (args != nullptr && std::holds_alternative<flutter::EncodableMap>(*args)) {
            const auto& map = std::get<flutter::EncodableMap>(*args);
            const auto show = map.find(flutter::EncodableValue("show"));
            if (show != map.end() && std::holds_alternative<std::string>(show->second)) {
              tray_show_label_ = Utf8ToWide(std::get<std::string>(show->second));
            }
            const auto quit = map.find(flutter::EncodableValue("quit"));
            if (quit != map.end() && std::holds_alternative<std::string>(quit->second)) {
              tray_quit_label_ = Utf8ToWide(std::get<std::string>(quit->second));
            }
          }
          result->Success();
        } else if (method == "setCornerRadius") {
          const auto* args = call.arguments();
          double radius = 12.0;
          if (args != nullptr && std::holds_alternative<double>(*args)) {
            radius = std::get<double>(*args);
          }
          const int preference = radius < 0.5 ? kDwmCornerNone : kDwmCornerRound;
          ::DwmSetWindowAttribute(hwnd, DWMWA_WINDOW_CORNER_PREFERENCE,
                                  &preference, sizeof(preference));
          result->Success();
        } else if (method == "isMaximized") {
          result->Success(flutter::EncodableValue(::IsZoomed(hwnd) != 0));
        } else if (method == "setBackdrop") {
          const auto* args = call.arguments();
          int64_t argb = -1;
          if (args != nullptr) {
            if (std::holds_alternative<int32_t>(*args)) {
              argb = std::get<int32_t>(*args);
            } else if (std::holds_alternative<int64_t>(*args)) {
              argb = std::get<int64_t>(*args);
            }
          }
          if (argb < 0) {
            result->Error("bad_color", "backdrop colour missing");
            return;
          }
          // COLORREF is 0x00BBGGRR. The DWM 1px border would otherwise show
          // the system accent colour as a stray line around the window.
          const COLORREF colour =
              RGB(static_cast<BYTE>((argb >> 16) & 0xFF),
                  static_cast<BYTE>((argb >> 8) & 0xFF),
                  static_cast<BYTE>(argb & 0xFF));
          ::DwmSetWindowAttribute(hwnd, DWMWA_BORDER_COLOR, &colour,
                                  sizeof(colour));
          result->Success();
        } else if (method == "startMove" || method == "startResize") {
          UINT hit = HTCAPTION;
          if (method == "startResize") {
            const auto* args = call.arguments();
            hit = args != nullptr && std::holds_alternative<std::string>(*args)
                      ? EdgeHit(std::get<std::string>(*args))
                      : HTNOWHERE;
          }
          if (hit == HTNOWHERE) {
            result->Error("bad_edge", "unknown resize edge");
            return;
          }
          ::ReleaseCapture();
          ::SendMessage(hwnd, WM_NCLBUTTONDOWN, hit, 0);
          result->Success();
        } else {
          result->NotImplemented();
        }
      });
}

bool FlutterWindow::OnCreate() {
  if (!Win32Window::OnCreate()) {
    return false;
  }

  // A window whose client area covers the whole frame (WM_NCCALCSIZE) loses
  // the automatic Windows 11 rounding. Ask DWM for it explicitly; older
  // Windows versions ignore the attribute.
  const HWND hwnd = GetHandle();
  if (hwnd != nullptr) {
    ::DwmSetWindowAttribute(hwnd, DWMWA_WINDOW_CORNER_PREFERENCE,
                            &kDwmCornerRound, sizeof(kDwmCornerRound));
    // Accept Explorer file drops; handled in MessageHandler (WM_DROPFILES).
    ::DragAcceptFiles(hwnd, TRUE);
  }

  RECT frame = GetClientArea();

  // The size here must match the window dimensions to avoid unnecessary surface
  // creation / destruction in the startup path.
  flutter_controller_ = std::make_unique<flutter::FlutterViewController>(
      frame.right - frame.left, frame.bottom - frame.top, project_);
  // Ensure that basic setup of the controller was successful.
  if (!flutter_controller_->engine() || !flutter_controller_->view()) {
    return false;
  }
  RegisterPlugins(flutter_controller_->engine());
  SetChildContent(flutter_controller_->view()->GetNativeWindow());
  SetupWindowChannel();

  flutter_controller_->engine()->SetNextFrameCallback([&]() {
    this->Show();
  });

  // Flutter can complete the first frame before the "show window" callback is
  // registered. The following call ensures a frame is pending to ensure the
  // window is shown. It is a no-op if the first frame hasn't completed yet.
  flutter_controller_->ForceRedraw();

  return true;
}

void FlutterWindow::OnDestroy() {
  RemoveTrayIcon();
  // Drop the channel before the engine so a late call cannot reach a torn
  // down Flutter instance.
  window_channel_.reset();
  if (flutter_controller_) {
    flutter_controller_ = nullptr;
  }

  Win32Window::OnDestroy();
}

LRESULT
FlutterWindow::MessageHandler(HWND hwnd, UINT const message,
                              WPARAM const wparam,
                              LPARAM const lparam) noexcept {
  if (message == WM_GETMINMAXINFO) {
    // The embedder may also constrain the window from its own box constraints;
    // answer first so our minimum size wins. Scale by the window DPI so a
    // high-DPI monitor cannot shrink the window below 960x640 physical pixels.
    auto* info = reinterpret_cast<MINMAXINFO*>(lparam);
    const UINT dpi = GetDpiForWindow(hwnd);
    if (dpi != 0) {
      info->ptMinTrackSize.x =
          MulDiv(kMinWindowWidth, static_cast<int>(dpi), 96);
      info->ptMinTrackSize.y =
          MulDiv(kMinWindowHeight, static_cast<int>(dpi), 96);
    }

    // A frameless window otherwise maximizes over the taskbar on Windows.
    // The client area now covers the whole window (WM_NCCALCSIZE), so the
    // maximized window is exactly the monitor work area.
    HMONITOR monitor = MonitorFromWindow(hwnd, MONITOR_DEFAULTTONEAREST);
    MONITORINFO monitor_info = {};
    monitor_info.cbSize = sizeof(monitor_info);
    if (monitor != nullptr && GetMonitorInfo(monitor, &monitor_info)) {
      info->ptMaxPosition.x = monitor_info.rcWork.left;
      info->ptMaxPosition.y = monitor_info.rcWork.top;
      info->ptMaxSize.x =
          monitor_info.rcWork.right - monitor_info.rcWork.left;
      info->ptMaxSize.y =
          monitor_info.rcWork.bottom - monitor_info.rcWork.top;
    }
    return 0;
  }

  // Close-to-tray: hide instead of quitting unless a forced quit is pending.
  if (message == WM_CLOSE && close_to_tray_ && !force_quit_) {
    HideToTray();
    return 0;
  }
  if (message == kTrayCallbackMessage) {
    const UINT mouse = static_cast<UINT>(LOWORD(lparam));
    if (mouse == WM_LBUTTONDBLCLK) {
      RestoreFromTray();
    } else if (mouse == WM_RBUTTONUP || mouse == WM_CONTEXTMENU) {
      ShowTrayMenu();
    }
    return 0;
  }
  if (message == WM_DROPFILES) {
    HandleDropFiles(reinterpret_cast<HDROP>(wparam));
    return 0;
  }

  // Give Flutter, including plugins, an opportunity to handle window messages.
  if (flutter_controller_) {
    std::optional<LRESULT> result =
        flutter_controller_->HandleTopLevelWindowProc(hwnd, message, wparam,
                                                      lparam);
    if (result) {
      return *result;
    }
  }

  switch (message) {
    case WM_FONTCHANGE:
      if (flutter_controller_) {
        flutter_controller_->engine()->ReloadSystemFonts();
      }
      break;
  }

  return Win32Window::MessageHandler(hwnd, message, wparam, lparam);
}

void FlutterWindow::EnsureTrayIcon() {
  if (tray_added_) {
    return;
  }
  const HWND hwnd = GetHandle();
  if (hwnd == nullptr) {
    return;
  }
  tray_data_ = {};
  tray_data_.cbSize = sizeof(tray_data_);
  tray_data_.hWnd = hwnd;
  tray_data_.uID = static_cast<UINT>(kTrayIconId);
  tray_data_.uFlags = NIF_MESSAGE | NIF_ICON | NIF_TIP;
  tray_data_.uCallbackMessage = kTrayCallbackMessage;
  HICON icon = ::LoadIconW(::GetModuleHandleW(nullptr), MAKEINTRESOURCEW(IDI_APP_ICON));
  if (icon == nullptr) {
    icon = ::LoadIconW(nullptr, IDI_APPLICATION);
  }
  tray_data_.hIcon = icon;
  wcscpy_s(tray_data_.szTip, L"EverGreen LAN");
  if (::Shell_NotifyIconW(NIM_ADD, &tray_data_)) {
    tray_added_ = true;
  }
}

void FlutterWindow::RemoveTrayIcon() {
  if (!tray_added_) {
    return;
  }
  tray_data_.uFlags = 0;
  ::Shell_NotifyIconW(NIM_DELETE, &tray_data_);
  tray_added_ = false;
}

void FlutterWindow::ShowBalloon(const std::string& title, const std::string& body) {
  EnsureTrayIcon();
  if (!tray_added_) {
    return;
  }
  const std::wstring wtitle = Utf8ToWide(title);
  const std::wstring wbody = Utf8ToWide(body);
  wcsncpy_s(tray_data_.szInfoTitle, wtitle.c_str(), _TRUNCATE);
  wcsncpy_s(tray_data_.szInfo, wbody.c_str(), _TRUNCATE);
  tray_data_.uFlags = NIF_MESSAGE | NIF_ICON | NIF_TIP | NIF_INFO;
  tray_data_.uTimeout = 5000;
  ::Shell_NotifyIconW(NIM_MODIFY, &tray_data_);
  tray_data_.uFlags = NIF_MESSAGE | NIF_ICON | NIF_TIP;
  tray_data_.szInfo[0] = L'\0';
}

void FlutterWindow::NotifyVisibility(bool hidden) {
  if (window_channel_) {
    window_channel_->InvokeMethod("trayVisibilityChanged",
                                  std::make_unique<flutter::EncodableValue>(hidden));
  }
}

bool FlutterWindow::HideToTray() {
  EnsureTrayIcon();
  if (!tray_added_) {
    return false; // No icon, no way back: keep the window on screen.
  }
  ::ShowWindow(GetHandle(), SW_HIDE);
  NotifyVisibility(true);
  return true;
}

void FlutterWindow::RestoreFromTray() {
  RemoveTrayIcon();
  ::ShowWindow(GetHandle(), SW_RESTORE);
  ::SetForegroundWindow(GetHandle());
  NotifyVisibility(false);
}

void FlutterWindow::ShowTrayMenu() {
  const HWND hwnd = GetHandle();
  HMENU menu = ::CreatePopupMenu();
  if (menu == nullptr) {
    return;
  }
  ::AppendMenuW(menu, MF_STRING, kTrayRestoreCmd, tray_show_label_.c_str());
  ::AppendMenuW(menu, MF_STRING, kTrayQuitCmd, tray_quit_label_.c_str());
  POINT pt{};
  ::GetCursorPos(&pt);
  ::SetForegroundWindow(hwnd);
  const UINT cmd = ::TrackPopupMenu(menu, TPM_RETURNCMD | TPM_RIGHTBUTTON, pt.x, pt.y, 0, hwnd, nullptr);
  ::DestroyMenu(menu);
  ::PostMessage(hwnd, WM_NULL, 0, 0);
  if (cmd == kTrayRestoreCmd) {
    RestoreFromTray();
  } else if (cmd == kTrayQuitCmd) {
    force_quit_ = true;
    RemoveTrayIcon();
    ::PostMessage(hwnd, WM_CLOSE, 0, 0);
  }
}

void FlutterWindow::HandleDropFiles(HDROP drop) {
  std::vector<flutter::EncodableValue> paths;
  const UINT count = ::DragQueryFileW(drop, 0xFFFFFFFF, nullptr, 0);
  for (UINT i = 0; i < count; i++) {
    const UINT len = ::DragQueryFileW(drop, i, nullptr, 0);
    std::vector<wchar_t> buf(static_cast<size_t>(len) + 1);
    if (::DragQueryFileW(drop, i, buf.data(), static_cast<UINT>(buf.size())) > 0) {
      paths.emplace_back(WideToUtf8(buf.data()));
    }
  }
  ::DragFinish(drop);
  if (window_channel_ && !paths.empty()) {
    window_channel_->InvokeMethod("filesDropped",
                                  std::make_unique<flutter::EncodableValue>(paths));
  }
}
