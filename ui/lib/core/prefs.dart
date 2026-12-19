// 界面偏好持久化:%APPDATA%\eglan\ui.json,纯 dart:io,无第三方依赖。
import 'dart:convert';
import 'dart:io';

enum EgThemeMode { light, dark, system }
enum EgNavMode { side, top }

class Prefs {
  static const defaultStun = 'stun.cloudflare.com:3478';
  // 旧版本的默认值;升级时只有仍在使用它的用户会被迁移到新默认。
  static const legacyStun = 'stun.l.google.com:19302';

  EgThemeMode themeMode = EgThemeMode.dark;
  EgNavMode navMode = EgNavMode.side;
  String lang = '';
  String name = '';
  int port = 47777;
  int mtu = 1400;
  String stun = defaultStun;
  bool onboarded = false;
  bool autoReconnect = true; // 启动时恢复上次房间(见 AppState 会话恢复)
  bool chatSave = true; // 聊天记录加密落盘保存
  bool closeToTray = true; // 关闭窗口隐藏到托盘而非退出
  bool autostart = false; // 开机自启(系统登录自启项,见 core/autostart.dart)
  int audioInId = -1; // 录音设备序号,-1 = 系统默认
  int audioOutId = -1; // 放音设备序号,-1 = 系统默认
  bool noiseGate = false; // 噪声门:安静时段以静音帧代替发出(滤环境声)
  String savedCode = ''; // DPAPI 保护后的房间码(见 core/dpapi.dart)
  String savedPeer = ''; // 成员侧:上次加入的房主地址 host:port
  String savedRole = ''; // host / guest
  // 外观参数(主色/字体/字号/圆角);旧主题字段已废弃,启动后会被清理。
  Map<String, dynamic>? appearance;

  File? _file;

  /// 应用数据目录(偏好文件所在目录);聊天记录等本地文件放这里。
  String? get dataDir => _file?.parent.path;

  static File? _resolve() {
    final path = resolvePath(
      isWindows: Platform.isWindows,
      isMacOS: Platform.isMacOS,
      env: Platform.environment,
    );
    return path == null ? null : File(path);
  }

  // 配置位置与平台有关,与文件系统无关;单独成函数便于跨平台测试。
  static String? resolvePath({
    required bool isWindows,
    required bool isMacOS,
    required Map<String, String> env,
  }) {
    if (isWindows) {
      final appData = env['APPDATA'];
      if (appData == null || appData.isEmpty) return null;
      return '$appData\\eglan\\ui.json';
    }
    final home = env['HOME'];
    if (home == null || home.isEmpty) return null;
    if (isMacOS) return '$home/Library/Application Support/eglan/ui.json';
    final xdg = env['XDG_CONFIG_HOME'];
    final base = (xdg == null || xdg.isEmpty) ? '$home/.config' : xdg;
    return '$base/eglan/ui.json';
  }

  // 启动即读;文件损坏按默认值处理,不阻塞界面。
  void loadSync() {
    _file = _resolve();
    final f = _file;
    if (f == null) return;
    try {
      final obj = jsonDecode(f.readAsStringSync()) as Map<String, dynamic>;
      themeMode = switch (obj['themeMode']) {
        'light' => EgThemeMode.light,
        'system' => EgThemeMode.system,
        _ => EgThemeMode.dark,
      };
      navMode = obj['navMode'] == 'top' ? EgNavMode.top : EgNavMode.side;
      lang = (obj['lang'] as String?) ?? '';
      name = (obj['name'] as String?) ?? '';
      port = (obj['port'] as num?)?.toInt() ?? 47777;
      mtu = (obj['mtu'] as num?)?.toInt() ?? 1400;
      final savedStun = (obj['stun'] as String?)?.trim() ?? '';
      stun = savedStun.isEmpty || savedStun == legacyStun ? defaultStun : savedStun;
      onboarded = obj['onboarded'] == true;
      autoReconnect = obj['autoReconnect'] != false;
      chatSave = obj['chatSave'] != false;
      closeToTray = obj['closeToTray'] != false;
      autostart = obj['autostart'] == true;
      audioInId = (obj['audioInId'] as num?)?.toInt() ?? -1;
      audioOutId = (obj['audioOutId'] as num?)?.toInt() ?? -1;
      noiseGate = obj['noiseGate'] == true;
      savedCode = (obj['savedCode'] as String?) ?? '';
      savedPeer = (obj['savedPeer'] as String?) ?? '';
      savedRole = (obj['savedRole'] as String?) ?? '';
      final a = obj['appearance'];
      appearance = a is Map ? Map<String, dynamic>.from(a) : null;
    } catch (_) {}
  }

  // 任何字段变化后调用;失败静默(偏好丢失可接受)。
  Future<void> save() async {
    final f = _file;
    if (f == null) return;
    try {
      await f.parent.create(recursive: true);
      await f.writeAsString(jsonEncode({
        'themeMode': themeMode.name,
        'navMode': navMode.name,
        'lang': lang,
        'name': name,
        'port': port,
        'mtu': mtu,
        'stun': stun,
        'onboarded': onboarded,
        'autoReconnect': autoReconnect,
        'chatSave': chatSave,
        'closeToTray': closeToTray,
        'autostart': autostart,
        'audioInId': audioInId,
        'audioOutId': audioOutId,
        'noiseGate': noiseGate,
        'savedCode': savedCode,
        'savedPeer': savedPeer,
        'savedRole': savedRole,
        if (appearance != null) 'appearance': appearance,
      }));
      // 文件里有(非 Windows 时明文的)房间码,权限收紧到仅本人可读写。
      if (!Platform.isWindows) {
        try {
          await Process.run('chmod', ['600', f.path]);
        } catch (_) {}
      }
    } catch (_) {}
  }
}
