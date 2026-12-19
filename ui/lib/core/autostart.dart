// 开机自启:在当前用户会话的登录自启项里登记本机 UI 可执行文件。
// 三平台各用系统原生机制,不需要管理员权限;失败返回 false 供界面回滚开关。
import 'dart:io';

class Autostart {
  static const _runKey = r'HKCU\Software\Microsoft\Windows\CurrentVersion\Run';
  static const _runName = 'EverGreen LAN';

  static String get _exe => Platform.resolvedExecutable;

  static String? get _home => Platform.environment['HOME'];

  static String? get _macPlist {
    final home = _home;
    if (home == null || home.isEmpty) return null;
    return '$home/Library/LaunchAgents/dev.eglan.autostart.plist';
  }

  static String? get _linuxDesktop {
    final home = _home;
    if (home == null || home.isEmpty) return null;
    final xdg = Platform.environment['XDG_CONFIG_HOME'];
    final base = (xdg == null || xdg.isEmpty) ? '$home/.config' : xdg;
    return '$base/autostart/eglan.desktop';
  }

  static Future<bool> setEnabled(bool on) async {
    try {
      if (Platform.isWindows) return on ? await _windowsSet() : await _windowsUnset();
      if (Platform.isMacOS) return on ? await _macSet() : await _macUnset();
      if (Platform.isLinux) return on ? await _linuxSet() : await _linuxUnset();
      return false;
    } catch (_) {
      return false;
    }
  }

  static Future<bool> isEnabled() async {
    try {
      if (Platform.isWindows) {
        final r = await Process.run('reg', ['query', _runKey, '/v', _runName]);
        return r.exitCode == 0 && (r.stdout as String).contains('eglan_ui');
      }
      if (Platform.isMacOS) {
        final p = _macPlist;
        return p != null && File(p).existsSync();
      }
      if (Platform.isLinux) {
        final p = _linuxDesktop;
        return p != null && File(p).existsSync();
      }
    } catch (_) {}
    return false;
  }

  static Future<bool> _windowsSet() async {
    final r = await Process.run('reg', [
      'add', _runKey, '/v', _runName, '/t', 'REG_SZ',
      '/d', '"$_exe"', '/f',
    ]);
    return r.exitCode == 0;
  }

  static Future<bool> _windowsUnset() async {
    final r = await Process.run('reg', [
      'delete', _runKey, '/v', _runName, '/f',
    ]);
    return r.exitCode == 0;
  }

  static String _xmlEscape(String s) =>
      s.replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;');

  static Future<bool> _macSet() async {
    final path = _macPlist;
    if (path == null) return false;
    final f = File(path);
    await f.parent.create(recursive: true);
    await f.writeAsString('''
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict>
  <key>Label</key><string>dev.eglan.autostart</string>
  <key>ProgramArguments</key>
  <array><string>${_xmlEscape(_exe)}</string></array>
  <key>RunAtLoad</key><true/>
</dict>
</plist>
''');
    // 已加载过的先卸再装,保证路径更新;卸载失败不算设置失败(文件已写对)。
    try {
      await Process.run('launchctl', ['unload', path]);
      await Process.run('launchctl', ['load', path]);
    } catch (_) {}
    return f.existsSync();
  }

  static Future<bool> _macUnset() async {
    final path = _macPlist;
    if (path == null) return false;
    try {
      await Process.run('launchctl', ['unload', path]);
    } catch (_) {}
    final f = File(path);
    if (await f.exists()) await f.delete();
    return !f.existsSync();
  }

  static String _desktopQuote(String s) {
    final escaped = s.replaceAll('\\', '\\\\').replaceAll('"', '\\"').replaceAll('\$', '\\\$');
    return '"$escaped"';
  }

  static Future<bool> _linuxSet() async {
    final path = _linuxDesktop;
    if (path == null) return false;
    final f = File(path);
    await f.parent.create(recursive: true);
    await f.writeAsString('''
[Desktop Entry]
Type=Application
Name=EverGreen LAN
Exec=${_desktopQuote(_exe)}
Terminal=false
X-GNOME-Autostart-enabled=true
''');
    return f.existsSync();
  }

  static Future<bool> _linuxUnset() async {
    final path = _linuxDesktop;
    if (path == null) return false;
    final f = File(path);
    if (await f.exists()) await f.delete();
    return !f.existsSync();
  }
}
