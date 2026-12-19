// 应用状态机:偏好、语言、核心桥与房间状态集中于此,ChangeNotifier 通知界面。
import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:math';
import 'dart:typed_data';

import 'package:flutter/widgets.dart';

import '../i18n.dart';
import 'appearance.dart';
import 'dpapi.dart';
import 'ipc.dart';
import 'prefs.dart';

enum RoomState { idle, hosting, joining, joined }

// 连接过程终端的一行;kind 决定配色与是否带跳动的进度点。
enum LogKind { ok, run, err }
class JoinLine {
  final LogKind kind;
  final String text;
  JoinLine(this.kind, this.text);
}

// 一条文件传输的界面状态:报价 → 进行中 → 完成/失败。
enum TransferPhase { offer, active, done, failed }

class TransferTask {
  final String id;
  final String peer; // 对端隧道 IP
  final String name; // 文件名(仅展示)
  final int size;
  final bool incoming;
  int done;
  TransferPhase phase;
  bool ok;
  String? error;
  String? path;

  TransferTask({
    required this.id,
    required this.peer,
    required this.name,
    required this.size,
    required this.incoming,
    this.done = 0,
    this.phase = TransferPhase.active,
    this.ok = false,
    this.error,
    this.path,
  });

  bool get finished => phase == TransferPhase.done || phase == TransferPhase.failed;
  bool get awaiting => phase == TransferPhase.offer;
  double get progress => size <= 0 ? 0 : (done / size).clamp(0.0, 1.0);
}

// 一条聊天消息:toIP 为空表示群聊,否则是发给该成员的私聊。
// 文件消息以气泡形式出现在同一时间线里:transferIds 关联传输任务,
// fileState/fileDone 由传输事件同步更新(a awaiting 等接收)。
class ChatMessage {
  final String id;
  final String fromIP;
  final String fromName;
  final String toIP;
  final String text;
  final int ts; // Unix 毫秒

  final bool isFile;
  final List<String> transferIds;
  final String fileName;
  final int fileSize;
  String fileState; // awaiting / active / done / failed / rejected
  int fileDone;
  String? filePath;
  String? fileError;
  bool recalled;

  ChatMessage({
    required this.id,
    required this.fromIP,
    required this.fromName,
    required this.toIP,
    required this.text,
    required this.ts,
    this.isFile = false,
    this.transferIds = const [],
    this.fileName = '',
    this.fileSize = 0,
    this.fileState = '',
    this.fileDone = 0,
    this.filePath,
    this.fileError,
    this.recalled = false,
  });
}

class AppState extends ChangeNotifier {
  final Prefs prefs = Prefs();
  final EgLangs langs = EgLangs();
  final IpcBridge bridge = IpcBridge();

  // 外观参数(主色/字体/字号/圆角),直接由设置页控件编辑。
  AppAppearance appearance = const AppAppearance();
  bool bridgeReady = false;
  String? bridgeProblem;

  // 运行权限:核心报告的是否已提权、能否一键提权。
  bool? admin;
  bool canElevate = false;
  bool _elevating = false;
  String? _corePath;

  bool get elevating => _elevating;

  RoomState room = RoomState.idle;
  String? code;      // 房间码展示形态 XXXX XXXX
  String? selfIp;    // 本机虚拟地址
  String? hostName;  // 房主机显示名(成员侧)
  List<Map<String, dynamic>> members = [];

  // 文件传输:本房间内的待接收报价、进行中与最近记录。
  List<TransferTask> transfers = [];

  // 聊天与通话:房间内消息流、成员名册(主机推送)、延迟表与一对一通话状态。
  List<ChatMessage> chatMessages = [];
  int unreadChat = 0; // 对端新消息/新文件数(聊天页打开时清零)
  bool chatPageActive = false; // 聊天页在栈上时不计未读
  List<Map<String, dynamic>> roster = []; // 主机推送的全员名单(成员侧用),主机侧为空顶替用 members
  Map<String, int> latencies = {}; // 隧道 IP → 往返毫秒
  final Set<String> blockedIPs = {}; // 本次会话拉黑的成员隧道 IP(仅内存,离房清空)
  String callPhase = 'idle'; // idle / outgoing / incoming / active / ended
  String? callPeerIP;
  String? callPeerName;
  String? callEndReason; // local / remote / rejected / busy / timeout / failed
  String? callError;
  bool callMuted = false;
  DateTime? callStartedAt;

  // 屏幕查看(只读):与通话同构的邀请状态机;帧为观看端收到的最新 JPEG。
  String screenState = 'idle'; // idle/outgoing/incoming/connecting/sharing/viewing/ended
  String? screenPeerIP;
  String? screenPeerName;
  String? screenEndReason; // local / remote / rejected / failed
  String? screenError;
  Uint8List? screenFrame;

  // 全局音乐:房主开播全员听;成员申请当 DJ 经房主批准后开播。
  String musicState = 'idle'; // idle/requesting/requested/approved/broadcasting/listening/ended
  String? musicPeerIP;
  String? musicPeerName;
  String? musicTitle;
  String? musicEndReason;
  String? musicError;
  bool musicMuted = false;
  bool _musicPrompting = false;
  bool _latencyRunning = false;

  // 入房审批(房主侧):待批准请求与开关。
  bool requireApproval = false;
  List<Map<String, dynamic>> pendingApprovals = [];

  // 群语音频道:本机是否在频道内、频道成员集合、最近发声者。
  bool voiceChannel = false;
  Set<String> voiceMembers = {};
  Set<String> speakingIPs = {};
  Map<String, double> voiceLevels = {}; // 成员 IP → 归一化电平(0~1,说话亮度/波形条用)
  double selfLevel = 0; // 本机麦克风电平(通话/频道条旁的竖条用)

  // 延迟历史( sparkline 用,最近 30 次成功测量的毫秒值)。
  Map<String, List<int>> latencyHistory = {};

  // 托盘与通知:窗口隐藏到托盘为 true;notifier 由外壳注入(系统气泡)。
  bool trayHidden = false;
  String chatDropTarget = ''; // 聊天页当前会话目标,拖拽文件发给它(空=群发)
  void Function(String title, String body)? notifier;
  // 系统文件对话框:非 Windows 平台由外壳注入原生通道实现(核心对话框仅 Windows)。
  Future<String?> Function(String title)? nativePickFile;
  Future<String?> Function(String title)? nativePickFolder;
  Future<String?> Function(String title, String name)? nativePickSave;

  String? _sessionSavedKey;
  String? _historyRoomKey;
  Timer? _histTimer;

  // 公网直连:开房后核心给出局域网地址;探测给出 NAT 映射地址。
  List<String> lanAddrs = [];
  String? publicAddr; // ip:port
  bool stunRunning = false;
  String? stunError;
  int _stunSeq = 0;

  // 局域网发现:核心在空闲时推送的房间快照与发现加入的失败原因。
  List<Map<String, dynamic>> discovered = [];
  String? discoverError;
  String? joiningCode; // 正在尝试加入的发现房间码,用于只标记那一张卡
  bool _joinFromDiscovery = false;

  List<JoinLine> joinLog = [];
  String? joinError; // errterm 标题行(核心原文)

  String _lastJoinId = '';
  String _lastHostId = '';
  bool _joinPending = false; // 请求已发出、首应答未回:挡住重复点击
  StreamSubscription<Map<String, dynamic>>? _sub;

  // 统一的权限错误出口:开房、入房、房间中断等任何路径遇到"需要管理员"时
  // 都写这里,界面只监听一个字段弹一次提权框,不再依赖某个按钮的返回值。
  String? permissionError;
  String? _permissionRetryKind; // 'create' / 'join',提权成功后重试哪一个动作
  Map<String, dynamic>? _lastJoinArgs; // 最近一次入房参数,供提权后重试

  // 只有权限类错误才写统一字段;一律上报,即使当前已经是管理员:
  // 提权之后建卡仍可能失败,那条原因必须让用户看见,不能因为“已是管理员”就静默。
  bool _needsAdmin(String message) =>
      message.contains('管理员权限') || message.contains('权限被拒');

  void reportPermissionError(String message, {String? retryKind}) {
    if (!_needsAdmin(message)) return;
    permissionError = message;
    _permissionRetryKind = retryKind;
    notifyListeners();
  }

  void clearPermissionError() {
    if (permissionError == null && _permissionRetryKind == null) return;
    permissionError = null;
    _permissionRetryKind = null;
    notifyListeners();
  }

  String? get permissionRetryKind => _permissionRetryKind;

  // 提权成功后重试最近一次入房(开房由界面 _goCreate 重试)。
  Future<void> retryLastJoin() async {
    final args = _lastJoinArgs;
    if (args == null) return;
    await joinRoom(
      args['code'] as String,
      args['peer'] as String,
      fromDiscovery: args['fromDiscovery'] as bool? ?? false,
    );
  }

  // ---- 启动 ----
  Future<void> init() async {
    prefs.loadSync();
    appearance = AppAppearance.fromMap(prefs.appearance);
    await langs.load();
    final saved = prefs.lang;
    langs.set(saved.isNotEmpty ? saved : EgLangs.detectSystem());
    if (prefs.name.isEmpty) {
      prefs.name = egDefaultName(Platform.environment['USERNAME']);
      unawaited(prefs.save());
    }
    final path = await IpcBridge.probe();
    if (path == null) {
      bridgeProblem = langs.t('err.bridgeMissing');
      notifyListeners();
      return;
    }
    try {
      _corePath = path;
      await bridge.start(path);
      bridgeReady = true;
      _sub = bridge.messages.listen(_onMessage, onError: (Object e) {
        bridgeProblem = e.toString();
        bridgeReady = false;
        _setRoom(RoomState.idle);
        notifyListeners();
      });
      _requestInitial();
      // 稍等片刻后按上次会话自动恢复(开关可在设置中关闭)。
      Future<void>.delayed(const Duration(milliseconds: 900), () {
        if (!inRoom) _restoreSession();
      });
    } catch (e) {
      bridgeProblem = e.toString();
    }
    notifyListeners();
  }

  // 首帧之后补拉一次状态与权限;失败不阻塞界面。
  void _requestInitial() {
    unawaited(bridge.request({'op': 'status'}, timeout: const Duration(seconds: 3)).catchError((_) => <String, dynamic>{}));
    unawaited(bridge.request({'op': 'env'}, timeout: const Duration(seconds: 3)).catchError((_) => <String, dynamic>{}));
  }

  @override
  void dispose() {
    _sub?.cancel();
    unawaited(bridge.dispose());
    super.dispose();
  }

  // ---- 语言与外观 ----
  void setLang(String code) {
    langs.set(code);
    prefs.lang = code;
    unawaited(prefs.save());
    notifyListeners();
  }

  void setThemeMode(EgThemeMode mode) {
    prefs.themeMode = mode;
    unawaited(prefs.save());
    notifyListeners();
  }

  void setNavMode(EgNavMode mode) {
    prefs.navMode = mode;
    unawaited(prefs.save());
    notifyListeners();
  }

  // 外观即时生效并持久化;没有主题选择/导入概念。
  void setAppearance(AppAppearance value) {
    appearance = value;
    prefs.appearance = value.toJson();
    unawaited(prefs.save());
    notifyListeners();
  }

  void resetAppearance() => setAppearance(const AppAppearance());

  void setName(String name) {
    final n = name.trim();
    if (n.isEmpty || n == prefs.name) return;
    prefs.name = n;
    unawaited(prefs.save());
    notifyListeners();
  }

  void setNet(int port, int mtu) {
    prefs.port = port;
    prefs.mtu = mtu;
    unawaited(prefs.save());
    notifyListeners();
  }

  // STUN 只影响下一次显式探测;换服务器后旧的公网地址不再可信。
  void setStun(String server) {
    final s = server.trim();
    if (s == prefs.stun) return;
    prefs.stun = s;
    publicAddr = null;
    stunError = null;
    _stunSeq++;
    stunRunning = false;
    unawaited(prefs.save());
    notifyListeners();
  }

  // 设置页试连:用独立套接字探测一次,不影响房间状态,也不改动偏好。
  // 成功返回规范化后的服务器与公网映射地址;失败抛出 IpcError。
  Future<({String server, String addr})> testStun(String server) async {
    if (!bridgeReady) throw IpcError(langs.t('err.coreNotRunning'));
    final ack = await bridge.request({
      'op': 'test-stun',
      'server': server,
    }, timeout: const Duration(seconds: 12));
    final ip = (ack['ip'] as String?)?.trim() ?? '';
    final port = (ack['port'] as num?)?.toInt() ?? 0;
    final normalized = (ack['server'] as String?)?.trim() ?? server.trim();
    if (ip.isEmpty || port <= 0) throw IpcError(langs.t('err.stunReply'));
    return (server: normalized, addr: '$ip:$port');
  }

  // 从房间套接字探测 NAT 映射;只有开房后核心才有可探测的套接字。
  Future<void> probePublic() async {
    if (room != RoomState.hosting || stunRunning) return;
    final seq = ++_stunSeq;
    stunRunning = true;
    stunError = null;
    notifyListeners();
    String? error;
    try {
      final ack = await bridge.request({
        'op': 'stun',
        'server': prefs.stun,
      }, timeout: const Duration(seconds: 8));
      final ip = (ack['ip'] as String?)?.trim() ?? '';
      final port = (ack['port'] as num?)?.toInt() ?? 0;
      if (ip.isEmpty || port <= 0) {
        error = langs.t('err.stunReply');
      } else if (seq == _stunSeq && room == RoomState.hosting) {
        publicAddr = '$ip:$port';
      }
    } on IpcError catch (e) {
      error = e.message;
    } finally {
      if (seq == _stunSeq) {
        stunRunning = false;
        stunError = error;
        notifyListeners();
      }
    }
  }

  void finishOnboarding() {
    prefs.onboarded = true;
    unawaited(prefs.save());
    notifyListeners();
  }

  // 只重启后台核心:界面监听本机回环端口,旧核心用 runas 拉起新核心,
  // 新核心连回后由界面接管;界面自身始终是普通权限。成功返回 null。
  Future<String?> elevateCore() async {
    if (_elevating) return null;
    if (!bridgeReady) return langs.t('err.coreNotRunning');
    if (admin == true) return null;
    final path = _corePath;
    if (path == null) return langs.t('err.bridgeMissing');
    _elevating = true;
    notifyListeners();
    await _clearCoreLog();

    ServerSocket? server;
    Socket? socket;
    try {
      final token = _randomToken();
      server = await ServerSocket.bind(InternetAddress.loopbackIPv4, 0);
      final ack = await bridge.request({
        'op': 'elevate-core',
        'addr': '127.0.0.1:${server.port}',
        'token': token,
      }, timeout: const Duration(minutes: 10)); // UAC 提示可能停留很久
      if (ack['relaunched'] != true) return null; // 已是管理员
      await bridge.stop(); // 旧核心已交棒,主动断开并抑制它的退出事件
      bridgeReady = false;
      notifyListeners();

      socket = await server.first.timeout(const Duration(seconds: 60));
      await bridge.adoptSocket(socket, token);
      socket = null; // 连接已交给桥,后续由桥管理
      bridgeReady = true;
      bridgeProblem = null;
      admin = true;
      canElevate = true;
      notifyListeners();

      final env = await bridge.request({'op': 'env'}, timeout: const Duration(seconds: 5));
      admin = env['admin'] == true;
      canElevate = env['canElevate'] == true;
      unawaited(bridge.request({'op': 'status'}, timeout: const Duration(seconds: 3)).catchError((_) => <String, dynamic>{}));
      return null;
    } on TimeoutException {
      await _restoreCore(path);
      // 授权框已经通过、新核心却没连回来:把核心自己写下的失败原因带上,
      // 否则用户和排查者只能看到一句"超时",永远不知道是权限被拒还是地址被占。
      final reason = await _readCoreLog();
      return reason == null
          ? langs.t('err.elevateTimeout')
          : '${langs.t('err.elevateTimeout')}($reason)';
    } on IpcError catch (e) {
      await _restoreCore(path);
      return e.message;
    } catch (e) {
      await _restoreCore(path);
      return e.toString();
    } finally {
      _elevating = false;
      try {
        await server?.close();
      } catch (_) {}
      socket?.destroy();
      notifyListeners();
    }
  }

  // 提权失败时恢复普通核心;UAC 取消时旧核心仍在,直接沿用。
  Future<void> _restoreCore(String path) async {
    if (bridge.running) {
      bridgeReady = true;
      return;
    }
    try {
      await bridge.start(path);
      _corePath = path;
      bridgeReady = true;
      bridgeProblem = null;
      _requestInitial();
    } catch (e) {
      bridgeReady = false;
      bridgeProblem = e.toString();
      _setRoom(RoomState.idle);
    }
  }

  // 提权核心的启动日志。核心由授权工具以 root 拉起,界面拿不到它的 stderr,
  // 只能事先清空、失败后读回,把"连不回来"的原因转成一句话。
  static Future<void> _clearCoreLog() async {
    if (!(Platform.isMacOS || Platform.isLinux)) return;
    try {
      final f = File(_coreLogPath);
      if (await f.exists()) await f.delete();
    } catch (_) {}
  }

  Future<String?> _readCoreLog() async {
    if (!(Platform.isMacOS || Platform.isLinux)) return null;
    try {
      final f = File(_coreLogPath);
      if (!await f.exists()) return null;
      final text = (await f.readAsString()).trim();
      if (text.isEmpty) return null;
      final line = text.split('\n').first.trim();
      return line.isEmpty ? null : line;
    } catch (_) {
      return null;
    }
  }

  static String get _coreLogPath =>
      '${Directory.systemTemp.path}${Platform.pathSeparator}egland-core.log';

  // 32 位十六进制令牌;核心在回环连接首行报出,界面据此确认对端身份。
  String _randomToken() {
    final r = Random.secure();
    final bytes = List<int>.generate(16, (_) => r.nextInt(256));
    return bytes.map((b) => b.toRadixString(16).padLeft(2, '0')).join();
  }

  // ---- 房间操作 ----
  // 开房间;返回 null 表示已进入 hosting,非 null 为错误原文(需要管理员等)。
  Future<String?> createRoom({String? code}) async {
    if (room != RoomState.idle) return null;
    discoverError = null;
    _lastHostId = '';
    try {
      final ack = await bridge.request({
        'op': 'start-host',
        'name': prefs.name,
        'listen': prefs.port,
        'mtu': prefs.mtu,
        if (code != null && code.isNotEmpty) 'code': code,
      }, timeout: const Duration(seconds: 30));
      _applyRoomFields(ack);
      notifyListeners();
      return null;
    } on IpcError catch (e) {
      reportPermissionError(e.message, retryKind: 'create');
      return e.message;
    }
  }

  // 入房;ack 后由 room-up 事件推进到 joined,失败回报走 err(带同一 id)。
  // fromDiscovery 为真时失败原因走 discoverError,留在主页内联提示。
  Future<void> joinRoom(String displayCode, String peer, {bool fromDiscovery = false}) async {
    if (room != RoomState.idle || _joinPending) return;
    _joinPending = true;
    discoverError = null;
    _joinFromDiscovery = fromDiscovery;
    joiningCode = fromDiscovery ? _normalized(displayCode) : null;
    if (!fromDiscovery) joinError = null;
    joinLog = [];
    notifyListeners();
    final codeDisp = _displayOf(displayCode);
    joinLog = [JoinLine(LogKind.ok, langs.t('log.resolve', {'code': codeDisp}))];
    // 记下本次入房参数:权限失败、提权成功后据此原样重试。
    _lastJoinArgs = {'code': displayCode, 'peer': peer, 'fromDiscovery': fromDiscovery};
    notifyListeners();
    try {
      final ack = await bridge.request({
        'op': 'join',
        'code': displayCode,
        'peer': _peerWithPort(peer),
        'name': prefs.name,
        'mtu': prefs.mtu,
      }, timeout: const Duration(seconds: 25));
      // ack(state=joining)只回执;真正的失败与成功都来自后续消息流。
      _lastJoinId = (ack['id'] as String?) ?? '';
      joinLog = [
        ...joinLog,
        JoinLine(LogKind.ok, langs.t('log.dial', {'peer': _peerWithPort(peer)})),
        JoinLine(LogKind.run, langs.t('log.tunnel')),
      ];
      _joinPending = false;
      room = RoomState.joining;
      notifyListeners();
    } on IpcError catch (e) {
      _joinPending = false;
      _joinFromDiscovery = false;
      joiningCode = null;
      if (fromDiscovery) {
        discoverError = e.message;
      } else {
        joinError = e.message;
        joinLog = [...joinLog, JoinLine(LogKind.err, e.message)];
      }
      room = RoomState.idle;
      reportPermissionError(e.message, retryKind: 'join');
      notifyListeners();
    }
  }

  Future<void> leaveRoom() async {
    if (room == RoomState.idle) return;
    try {
      await bridge.request({'op': 'stop'}, timeout: const Duration(seconds: 10));
    } on IpcError catch (_) {
      // stop 幂等;失败也按已离开处理,界面回主页。
    }
    discoverError = null;
    _clearSavedSession(); // 主动离房不再自动恢复本次会话
    _setRoom(RoomState.idle);
    notifyListeners();
  }

  Future<void> refreshMembers() async {
    if (room != RoomState.hosting && room != RoomState.joined) return;
    try {
      await bridge.request({'op': 'members'}, timeout: const Duration(seconds: 5));
    } on IpcError catch (_) {}
  }

  // ---- 文件传输 ----
  // 系统原生对话框;取消返回 null。超时给足,用户可能慢慢找文件。
  // 非 Windows 平台核心没有对话框实现,改走界面进程的原生通道。
  Future<String?> pickFile({String? title}) async {
    if (!Platform.isWindows && nativePickFile != null) {
      return nativePickFile!(title ?? langs.t('tr.pickTitle'));
    }
    final ack = await bridge.request({
      'op': 'pick-file',
      'title': title ?? langs.t('tr.pickTitle'),
    }, timeout: const Duration(minutes: 5));
    if (ack['cancel'] == true) return null;
    final path = (ack['path'] as String?) ?? '';
    return path.isEmpty ? null : path;
  }

  // 选择文件夹(整包发送时先在核心侧打成 zip);取消返回 null。
  Future<String?> pickFolder({String? title}) async {
    if (!Platform.isWindows && nativePickFolder != null) {
      return nativePickFolder!(title ?? langs.t('tr.pickFolderTitle'));
    }
    final ack = await bridge.request({
      'op': 'pick-folder',
      'title': title ?? langs.t('tr.pickFolderTitle'),
    }, timeout: const Duration(minutes: 5));
    if (ack['cancel'] == true) return null;
    final path = (ack['path'] as String?) ?? '';
    return path.isEmpty ? null : path;
  }

  Future<String?> pickSave(String suggestedName) async {
    if (!Platform.isWindows && nativePickSave != null) {
      return nativePickSave!(langs.t('tr.saveTitle'), suggestedName);
    }
    final ack = await bridge.request({
      'op': 'pick-save',
      'title': langs.t('tr.saveTitle'),
      'name': suggestedName,
    }, timeout: const Duration(minutes: 5));
    if (ack['cancel'] == true) return null;
    final path = (ack['path'] as String?) ?? '';
    return path.isEmpty ? null : path;
  }

  // 发送文件;返回错误原文,null 表示已交给核心。
  Future<String?> sendFile(String path, {String? to}) async {
    if (!inRoom) return '尚未进入房间';
    var size = 0;
    try {
      size = await File(path).length();
    } catch (_) {}
    try {
      final ack = await bridge.request({
        'op': 'send-file',
        'path': path,
        if (to != null && to.isNotEmpty) 'to': to,
      }, timeout: const Duration(seconds: 15));
      final id = (ack['transfer'] as String?) ?? '';
      if (id.isEmpty) return '核心没有返回传输编号';
      _addTransfer(TransferTask(
        id: id,
        peer: to ?? (room == RoomState.joined ? hostAddr : ''),
        name: _baseName(path),
        size: size,
        incoming: false,
      ));
      notifyListeners();
      return null;
    } on IpcError catch (e) {
      return e.message;
    }
  }

  // 接受报价:先弹保存对话框,再回核心。取消不算错误。
  Future<String?> acceptTransfer(TransferTask t) async {
    String? path;
    try {
      path = await pickSave(t.name);
    } on IpcError catch (e) {
      return e.message;
    }
    if (path == null) return null;
    try {
      await bridge.request({
        'op': 'accept-file',
        'transfer': t.id,
        'path': path,
      }, timeout: const Duration(seconds: 10));
      t.phase = TransferPhase.active;
      t.path = path;
      notifyListeners();
      return null;
    } on IpcError catch (e) {
      return e.message;
    }
  }

  Future<String?> rejectTransfer(TransferTask t) async {
    try {
      await bridge.request({
        'op': 'reject-file',
        'transfer': t.id,
      }, timeout: const Duration(seconds: 10));
      transfers.remove(t);
      notifyListeners();
      return null;
    } on IpcError catch (e) {
      return e.message;
    }
  }

  void clearFinishedTransfers() {
    transfers.removeWhere((t) => t.finished);
    notifyListeners();
  }

  // 对端显示名:主机看成员名册,成员看房主名;找不到时退回 IP。
  String peerLabel(String ip) {
    if (ip.isEmpty) return '—';
    if (ip == selfIp) return prefs.name;
    if (room == RoomState.joined && ip == hostAddr) return hostName ?? ip;
    for (final m in members) {
      if ((m['ip'] as String?) == ip) return (m['name'] as String?) ?? ip;
    }
    return ip;
  }

  // ---- 延迟 ----
  List<String> _latencyTargets() {
    final out = <String>[];
    void add(String ip) {
      if (ip.isNotEmpty && ip != (selfIp ?? '') && !out.contains(ip)) out.add(ip);
    }

    if (room == RoomState.hosting) {
      for (final m in members) {
        add((m['ip'] as String?) ?? '');
      }
    } else if (room == RoomState.joined) {
      add(hostAddr);
      for (final r in roster) {
        add((r['ip'] as String?) ?? '');
      }
      for (final m in members) {
        add((m['ip'] as String?) ?? '');
      }
    }
    return out;
  }

  // 逐个测成员往返时延(成员经主机中继时测得的是全程往返),结果存 latencies。
  Future<void> refreshLatencies() async {
    if (!inRoom || _latencyRunning) return;
    _latencyRunning = true;
    try {
      for (final ip in _latencyTargets()) {
        if (!inRoom) break;
        try {
          final ack = await bridge.request({'op': 'ping', 'peer': ip}, timeout: const Duration(seconds: 4));
          final ms = (ack['ms'] as num?)?.toInt();
          if (ms != null) {
            latencies[ip] = ms;
            final hist = latencyHistory.putIfAbsent(ip, () => []);
            hist.add(ms);
            if (hist.length > 30) hist.removeRange(0, hist.length - 30);
          } else {
            latencies.remove(ip);
          }
        } catch (_) {
          latencies.remove(ip);
        }
        notifyListeners();
      }
    } finally {
      _latencyRunning = false;
    }
  }

  // ---- 聊天 ----
  Future<void> sendChat(String toIP, String text) async {
    if (!inRoom || text.trim().isEmpty) return;
    try {
      await bridge.request({'op': 'chat-send', 'to': toIP, 'text': text}, timeout: const Duration(seconds: 10));
    } catch (_) {}
  }

  void applyChatMessage(Map<String, dynamic> msg) {
    final id = (msg['id'] as String?) ?? '';
    final from = (msg['from'] as String?) ?? '';
    if (blockedIPs.contains(from)) return; // 会话级拉黑:之后消息直接丢弃
    if (id.isEmpty || chatMessages.any((m) => m.id == id && m.fromIP == from)) return;
    chatMessages.add(ChatMessage(
      id: id,
      fromIP: from,
      fromName: (msg['peerName'] as String?) ?? '',
      toIP: (msg['to'] as String?) ?? '',
      text: (msg['text'] as String?) ?? '',
      ts: (msg['ts'] as num?)?.toInt() ?? 0,
    ));
    if (chatMessages.length > 300) {
      chatMessages.removeRange(0, chatMessages.length - 300);
    }
    if (from != (selfIp ?? '') && !chatPageActive) {
      unreadChat++;
      if (trayHidden) {
        final who = (msg['peerName'] as String?) ?? '';
        final text = (msg['text'] as String?) ?? '';
        _notify(who.isEmpty ? from : who, text.length > 60 ? '${text.substring(0, 60)}…' : text);
      }
    }
    _saveChatHistory();
  }

  void clearUnreadChat() {
    if (unreadChat == 0) return;
    unreadChat = 0;
    notifyListeners();
  }

  // ---- 会话级拉黑与房主管理 ----
  bool isBlocked(String ip) => blockedIPs.contains(ip);

  void toggleBlock(String ip) {
    if (ip.isEmpty || ip == (selfIp ?? '')) return;
    if (!blockedIPs.remove(ip)) blockedIPs.add(ip);
    notifyListeners();
  }

  Future<void> setMemberMuted(String ip, bool muted) async {
    try {
      await bridge.request({'op': 'mute-member', 'peer': ip, 'muted': muted});
    } catch (_) {}
    await refreshMembers();
  }

  Future<void> kickMember(String ip, bool rotate) async {
    try {
      await bridge.request({'op': 'kick-member', 'peer': ip, 'rotate': rotate});
    } catch (_) {}
    await refreshMembers();
  }

  // 在聊天时间线里追加一条文件气泡(发出/收到的文件共用同一形态)。
  void _appendFileBubble({
    required String fromIP,
    required String toIP,
    required List<String> transferIds,
    required String fileName,
    required int fileSize,
    required bool incoming,
  }) {
    if (transferIds.isEmpty) return;
    if (chatMessages.any((m) => m.isFile && m.transferIds.any(transferIds.contains))) return;
    chatMessages.add(ChatMessage(
      id: 'file-${transferIds.first}',
      fromIP: fromIP,
      fromName: peerLabel(fromIP),
      toIP: toIP,
      text: '',
      ts: DateTime.now().millisecondsSinceEpoch,
      isFile: true,
      transferIds: List.of(transferIds),
      fileName: fileName,
      fileSize: fileSize,
      fileState: incoming ? 'awaiting' : 'active',
    ));
    if (incoming && !chatPageActive) {
      unreadChat++;
      if (trayHidden) {
        _notify(peerLabel(fromIP), fileName);
      }
    }
    _saveChatHistory();
  }

  // 把传输进度/结果同步到对应的文件气泡上(群发时多条传输聚合到一条气泡)。
  void _syncFileBubbles(String transferId, {String? state, int? done, String? path, String? error}) {
    for (final m in chatMessages) {
      if (!m.isFile || !m.transferIds.contains(transferId)) continue;
      if (done != null) {
        // 群发气泡:累计各条传输的已传字节。
        var total = 0;
        for (final id in m.transferIds) {
          final t = _transferOf(id);
          total += id == transferId ? done : (t?.done ?? 0);
        }
        m.fileDone = total;
      }
      if (state != null) m.fileState = state;
      if (path != null && path.isNotEmpty) m.filePath = path;
      if (error != null && error.isNotEmpty) m.fileError = error;
    }
    _saveChatHistory();
  }

  // 聊天里发文件(单发):成功后在时间线里出现发送中的文件气泡。
  Future<String?> sendFileChat(String path, {required String toIP}) async {
    if (!inRoom) return '尚未进入房间';
    var size = 0;
    try {
      size = await File(path).length();
    } catch (_) {}
    try {
      final ack = await bridge.request({
        'op': 'send-file',
        'path': path,
        'to': toIP,
      }, timeout: const Duration(seconds: 15));
      final id = (ack['transfer'] as String?) ?? '';
      if (id.isEmpty) return '核心没有返回传输编号';
      _addTransfer(TransferTask(id: id, peer: toIP, name: _baseName(path), size: size, incoming: false));
      _appendFileBubble(
        fromIP: selfIp ?? '',
        toIP: toIP,
        transferIds: [id],
        fileName: _baseName(path),
        fileSize: size,
        incoming: false,
      );
      notifyListeners();
      return null;
    } on IpcError catch (e) {
      return e.message;
    }
  }

  // 聊天里发文件(群发):逐个成员各发一份,气泡合并为一条聚合进度。
  Future<String?> sendFileToAllChat(String path) async {
    if (!inRoom) return '尚未进入房间';
    final targets = <String>[];
    void add(String ip) {
      if (ip.isNotEmpty && ip != (selfIp ?? '') && !targets.contains(ip)) targets.add(ip);
    }

    if (room == RoomState.hosting) {
      for (final m in members) {
        add((m['ip'] as String?) ?? '');
      }
    } else {
      add(hostAddr);
      for (final r in roster) {
        add((r['ip'] as String?) ?? '');
      }
    }
    if (targets.isEmpty) return langs.t('tr.noMember');
    var size = 0;
    try {
      size = await File(path).length();
    } catch (_) {}
    final ids = <String>[];
    String? lastError;
    for (final ip in targets) {
      try {
        final ack = await bridge.request({
          'op': 'send-file',
          'path': path,
          'to': ip,
        }, timeout: const Duration(seconds: 15));
        final id = (ack['transfer'] as String?) ?? '';
        if (id.isEmpty) {
          lastError = '核心没有返回传输编号';
          continue;
        }
        ids.add(id);
        _addTransfer(TransferTask(id: id, peer: ip, name: _baseName(path), size: size, incoming: false));
      } on IpcError catch (e) {
        lastError = e.message;
      }
    }
    if (ids.isEmpty) return lastError ?? '发送失败';
    _appendFileBubble(
      fromIP: selfIp ?? '',
      toIP: '',
      transferIds: ids,
      fileName: _baseName(path),
      fileSize: size,
      incoming: false,
    );
    notifyListeners();
    return null;
  }

  // ---- 通话 ----
  bool get inCall => callPhase == 'active';
  bool get callBusy => callPhase == 'outgoing' || callPhase == 'incoming' || callPhase == 'active';

  Future<void> inviteCall(String peerIP) async {
    if (!inRoom || peerIP.isEmpty || callBusy) return;
    try {
      await bridge.request({'op': 'call-invite', 'peer': peerIP, 'inDev': prefs.audioInId, 'outDev': prefs.audioOutId, 'gate': prefs.noiseGate});
    } catch (_) {}
  }

  Future<void> respondCall(bool accept) async {
    try {
      await bridge.request({'op': 'call-respond', 'accept': accept, 'inDev': prefs.audioInId, 'outDev': prefs.audioOutId, 'gate': prefs.noiseGate});
    } catch (_) {}
  }

  Future<void> hangupCall() async {
    try {
      await bridge.request({'op': 'call-hangup'});
    } catch (_) {}
  }

  Future<void> setNoiseGate(bool on) async {
    prefs.noiseGate = on;
    unawaited(prefs.save());
    notifyListeners();
    try {
      await bridge.request({'op': 'call-gate', 'enabled': on});
    } catch (_) {}
  }

  Future<void> setCallMuted(bool muted) async {
    callMuted = muted;
    notifyListeners();
    try {
      await bridge.request({'op': 'call-mute', 'muted': muted});
    } catch (_) {}
  }

  void clearCallEnded() {
    if (callPhase != 'ended') return;
    callPhase = 'idle';
    callPeerIP = null;
    callPeerName = null;
    callEndReason = null;
    callError = null;
    callStartedAt = null;
    callMuted = false;
    notifyListeners();
  }

  void applyCallState(Map<String, dynamic> msg) {
    final state = (msg['state'] as String?) ?? '';
    if (state.isEmpty) return;
    callPhase = state;
    final peer = (msg['peer'] as String?) ?? '';
    if (peer.isNotEmpty) callPeerIP = peer;
    final pname = (msg['peerName'] as String?) ?? '';
    if (pname.isNotEmpty) callPeerName = pname;
    if (state == 'active' && callStartedAt == null) {
      callStartedAt = DateTime.now();
    }
    if (state == 'ended') {
      callEndReason = (msg['reason'] as String?) ?? '';
      callError = (msg['error'] as String?) ?? '';
      callStartedAt = null;
      callMuted = false;
    }
    if (state == 'idle') {
      callPeerIP = null;
      callPeerName = null;
      callEndReason = null;
      callError = null;
      callStartedAt = null;
      callMuted = false;
    }
  }

  // ---- 屏幕查看(只读) ----
  bool get screenBusy =>
      screenState == 'outgoing' ||
      screenState == 'incoming' ||
      screenState == 'connecting' ||
      screenState == 'sharing' ||
      screenState == 'viewing';

  Future<void> inviteScreen(String peerIP) async {
    if (!inRoom || peerIP.isEmpty || screenBusy) return;
    try {
      await bridge.request({'op': 'screen-invite', 'peer': peerIP});
    } catch (_) {}
  }

  Future<void> respondScreen(bool accept) async {
    try {
      await bridge.request({'op': 'screen-respond', 'accept': accept});
    } catch (_) {}
  }

  Future<void> stopScreen() async {
    try {
      await bridge.request({'op': 'screen-stop'});
    } catch (_) {}
  }

  void clearScreenEnded() {
    if (screenState != 'ended') return;
    screenState = 'idle';
    screenPeerIP = null;
    screenPeerName = null;
    screenEndReason = null;
    screenError = null;
    screenFrame = null;
    notifyListeners();
  }

  void applyScreenState(Map<String, dynamic> msg) {
    final state = (msg['state'] as String?) ?? '';
    if (state.isEmpty) return;
    screenState = state;
    final peer = (msg['peer'] as String?) ?? '';
    if (peer.isNotEmpty) screenPeerIP = peer;
    final pname = (msg['peerName'] as String?) ?? '';
    if (pname.isNotEmpty) screenPeerName = pname;
    if (state == 'ended') {
      screenEndReason = (msg['reason'] as String?) ?? '';
      screenError = (msg['error'] as String?) ?? '';
      screenFrame = null;
    }
    if (state == 'idle') {
      screenPeerIP = null;
      screenPeerName = null;
      screenEndReason = null;
      screenError = null;
      screenFrame = null;
    }
  }

  void applyScreenFrame(Map<String, dynamic> msg) {
    final data = (msg['data'] as String?) ?? '';
    if (data.isEmpty) return;
    try {
      screenFrame = base64Decode(data);
    } catch (_) {}
  }

  // ---- 全局音乐 ----
  bool get musicBusy => musicState != 'idle' && musicState != 'ended';

  Future<String?> playMusicFile(String path) async {
    try {
      await bridge.request({'op': 'music-play', 'path': path});
      return null;
    } on IpcError catch (e) {
      return e.message;
    }
  }

  Future<void> requestMusicDJ() async {
    if (!inRoom || musicBusy) return;
    try {
      await bridge.request({'op': 'music-request'});
    } catch (_) {}
  }

  Future<void> respondMusicDJ(bool accept) async {
    try {
      await bridge.request({'op': 'music-respond', 'accept': accept});
    } catch (_) {}
  }

  Future<void> stopMusic() async {
    try {
      await bridge.request({'op': 'music-stop'});
    } catch (_) {}
  }

  Future<void> setMusicMuted(bool muted) async {
    musicMuted = muted;
    notifyListeners();
    try {
      await bridge.request({'op': 'music-mute', 'muted': muted});
    } catch (_) {}
  }

  void clearMusicEnded() {
    if (musicState != 'ended') return;
    musicState = 'idle';
    musicPeerIP = null;
    musicPeerName = null;
    musicTitle = null;
    musicEndReason = null;
    musicError = null;
    notifyListeners();
  }

  void applyMusicState(Map<String, dynamic> msg) {
    final state = (msg['state'] as String?) ?? '';
    if (state.isEmpty) return;
    musicState = state;
    final peer = (msg['peer'] as String?) ?? '';
    if (peer.isNotEmpty) musicPeerIP = peer;
    final pname = (msg['peerName'] as String?) ?? '';
    if (pname.isNotEmpty) musicPeerName = pname;
    final title = (msg['title'] as String?) ?? '';
    if (title.isNotEmpty) musicTitle = title;
    if (state == 'ended') {
      musicEndReason = (msg['reason'] as String?) ?? '';
      musicError = (msg['error'] as String?) ?? '';
    }
    if (state == 'idle') {
      musicPeerIP = null;
      musicPeerName = null;
      musicTitle = null;
      musicEndReason = null;
      musicError = null;
    }
    if (state == 'approved') {
      // 房主刚批:立刻让 DJ 选文件开播(只能触发一次)。
      unawaited(_promptDJFile());
    }
  }

  Future<void> _promptDJFile() async {
    if (_musicPrompting) return;
    _musicPrompting = true;
    try {
      final path = await pickFile(title: langs.t('music.pickFile'));
      _musicPrompting = false;
      if (path != null && musicState == 'approved') {
        await playMusicFile(path);
      }
    } catch (_) {
      _musicPrompting = false;
    }
  }

  // ---- 入房审批(房主侧) ----
  Future<void> refreshApprovals() async {
    if (room != RoomState.hosting) return;
    try {
      final ack = await bridge.request({'op': 'approvals'}, timeout: const Duration(seconds: 3));
      pendingApprovals = ((ack['list'] as List<dynamic>?) ?? []).cast<Map<String, dynamic>>();
      requireApproval = ack['requireApproval'] == true;
      notifyListeners();
    } catch (_) {}
  }

  Future<void> setRequireApproval(bool v) async {
    requireApproval = v;
    notifyListeners();
    try {
      await bridge.request({'op': 'set-require-approval', 'enabled': v});
    } catch (_) {}
  }

  Future<void> approveJoin(String pub, bool accept) async {
    pendingApprovals.removeWhere((p) => p['pub'] == pub);
    notifyListeners();
    try {
      await bridge.request({'op': 'approve-join', 'pub': pub, 'accept': accept});
    } catch (_) {}
    await refreshApprovals();
  }

  // ---- 群语音频道 ----
  List<String> _channelPeers() {
    final out = <String>[];
    void add(String ip) {
      if (ip.isNotEmpty && ip != (selfIp ?? '') && !out.contains(ip)) out.add(ip);
    }

    if (room == RoomState.hosting) {
      for (final m in members) {
        add((m['ip'] as String?) ?? '');
      }
    } else if (room == RoomState.joined) {
      add(hostAddr);
      for (final r in roster) {
        add((r['ip'] as String?) ?? '');
      }
    }
    return out;
  }

  Future<void> toggleVoiceChannel() async {
    if (!inRoom) return;
    final join = !voiceChannel;
    if (join && callBusy) return;
    try {
      final ack = await bridge.request({
        'op': 'voice-channel',
        'join': join,
        'peers': _channelPeers(),
        'inDev': prefs.audioInId,
        'outDev': prefs.audioOutId,
        'gate': prefs.noiseGate,
      }, timeout: const Duration(seconds: 10));
      voiceChannel = join;
      if (join) callMuted = false; // 核心每次入频道都重置未静音,本地标记同步
      final list = ack['members'];
      if (list is List) {
        voiceMembers = list.map((e) => e.toString()).toSet();
      }
      if (!join) voiceMembers = {};
      notifyListeners();
    } catch (_) {}
  }

  Future<void> refreshSpeaking() async {
    if (!voiceChannel && !inCall) return;
    try {
      final ack = await bridge.request({'op': 'voice-speaking'}, timeout: const Duration(seconds: 3));
      final next = ((ack['speaking'] as List<dynamic>?) ?? []).map((e) => e.toString()).toSet();
      final rawLevels = ack['levels'];
      final nextLevels = <String, double>{};
      if (rawLevels is Map) {
        rawLevels.forEach((k, v) {
          if (v is num) nextLevels[k.toString()] = (v.toDouble() * 2.2).clamp(0.0, 1.0);
        });
      }
      final rawSelf = ack['selfLevel'];
      final nextSelf = rawSelf is num ? (rawSelf.toDouble() * 2.2).clamp(0.0, 1.0) : 0.0;
      var changed = next.length != speakingIPs.length || !next.containsAll(speakingIPs);
      if ((nextSelf - selfLevel).abs() > 0.04) changed = true;
      if (!changed && nextLevels.length == voiceLevels.length) {
        for (final e in nextLevels.entries) {
          if (((voiceLevels[e.key] ?? 0) - e.value).abs() > 0.04) {
            changed = true;
            break;
          }
        }
      } else if (nextLevels.length != voiceLevels.length) {
        changed = true;
      }
      if (changed) {
        speakingIPs = next;
        voiceLevels = nextLevels;
        selfLevel = nextSelf;
        notifyListeners();
      }
    } catch (_) {}
  }

  // ---- 消息撤回 ----
  Future<void> recallMessage(ChatMessage m) async {
    if (!inRoom || m.fromIP != (selfIp ?? '')) return;
    try {
      await bridge.request({'op': 'chat-recall', 'msgId': m.id, 'to': m.toIP});
    } catch (_) {}
  }

  void applyChatRecall(String id, String fromIP) {
    final now = DateTime.now().millisecondsSinceEpoch;
    for (final m in chatMessages) {
      if (m.id == id && m.fromIP == fromIP) {
        // 与发送方界面同一把尺:超过 2 分钟(或时间戳明显来自未来)的撤回不生效。
        if (now - m.ts > 120000 || m.ts > now + 300000) return;
        m.recalled = true;
        _saveChatHistory();
        return;
      }
    }
  }

  // ---- 会话保存与恢复(房间码经 DPAPI 保护后落盘) ----
  String _roomCodeNorm() {
    var norm = (code ?? '').replaceAll(' ', '');
    if (norm.isEmpty && _lastJoinArgs != null) {
      norm = ((_lastJoinArgs!['code'] as String?) ?? '').replaceAll(' ', '');
    }
    return norm;
  }

  void _maybeSaveSession() {
    if (!inRoom || !prefs.autoReconnect) return;
    final role = room == RoomState.hosting ? 'host' : 'guest';
    final codeNorm = _roomCodeNorm();
    if (codeNorm.isEmpty) return;
    var peer = '';
    if (role == 'guest') {
      peer = (_lastJoinArgs?['peer'] as String?) ?? '';
      if (peer.isEmpty) return;
    }
    final key = '$role|$codeNorm|$peer';
    if (_sessionSavedKey == key) return;
    _sessionSavedKey = key;
    prefs.savedCode = dpapiProtect(codeNorm);
    prefs.savedPeer = peer;
    prefs.savedRole = role;
    unawaited(prefs.save());
  }

  void _clearSavedSession() {
    if (prefs.savedCode.isEmpty && prefs.savedPeer.isEmpty) return;
    prefs.savedCode = '';
    prefs.savedPeer = '';
    prefs.savedRole = '';
    _sessionSavedKey = null;
    unawaited(prefs.save());
  }

  void _restoreSession() {
    if (!prefs.autoReconnect || inRoom || room != RoomState.idle) return;
    final restored = dpapiUnprotect(prefs.savedCode);
    if (restored.isEmpty) return;
    if (prefs.savedRole == 'guest') {
      if (prefs.savedPeer.isEmpty) return;
      unawaited(joinRoom(restored, prefs.savedPeer));
    } else if (prefs.savedRole == 'host') {
      unawaited(createRoom(code: restored));
    }
  }

  // ---- 聊天记录(DPAPI 加密落盘,按房间码分文件) ----
  String _fnvHex(String s) {
    var h = 0x811c9dc5;
    for (final c in s.codeUnits) {
      h ^= c;
      h = (h * 0x01000193) & 0xffffffff;
    }
    return h.toRadixString(16).padLeft(8, '0');
  }

  File? _historyFile(String codeNorm) {
    final dir = prefs.dataDir;
    if (dir == null || codeNorm.isEmpty) return null;
    return File('$dir${Platform.pathSeparator}chat-history-${_fnvHex(codeNorm)}.dpapi');
  }

  void _loadChatHistory(String codeNorm) {
    if (codeNorm.isEmpty) return;
    final f = _historyFile(codeNorm);
    if (f == null) return;
    try {
      if (!f.existsSync()) return;
      final plain = dpapiUnprotect(f.readAsStringSync());
      if (plain.isEmpty) return;
      final list = jsonDecode(plain) as List<dynamic>;
      final loaded = <ChatMessage>[];
      for (final e in list) {
        final m = e as Map<String, dynamic>;
        final state = (m['fileState'] as String?) ?? '';
        loaded.add(ChatMessage(
          id: (m['id'] as String?) ?? '',
          fromIP: (m['fromIP'] as String?) ?? '',
          fromName: (m['fromName'] as String?) ?? '',
          toIP: (m['toIP'] as String?) ?? '',
          text: (m['text'] as String?) ?? '',
          ts: (m['ts'] as num?)?.toInt() ?? 0,
          isFile: m['isFile'] == true,
          transferIds: ((m['transferIds'] as List<dynamic>?) ?? []).map((x) => x.toString()).toList(),
          fileName: (m['fileName'] as String?) ?? '',
          fileSize: (m['fileSize'] as num?)?.toInt() ?? 0,
          fileState: state == 'awaiting' || state == 'active' ? 'failed' : state,
          fileDone: (m['fileDone'] as num?)?.toInt() ?? 0,
          filePath: m['filePath'] as String?,
          fileError: m['fileError'] as String?,
          recalled: m['recalled'] == true,
        ));
      }
      if (loaded.isNotEmpty && chatMessages.isEmpty) {
        chatMessages = loaded;
      }
    } catch (_) {}
  }

  void _saveChatHistory() {
    final codeNorm = _roomCodeNorm();
    final f = _historyFile(codeNorm);
    if (f == null) return;
    _histTimer?.cancel();
    _histTimer = Timer(const Duration(milliseconds: 600), () async {
      try {
        final data = jsonEncode([
          for (final m in chatMessages)
            {
              'id': m.id,
              'fromIP': m.fromIP,
              'fromName': m.fromName,
              'toIP': m.toIP,
              'text': m.text,
              'ts': m.ts,
              'isFile': m.isFile,
              'transferIds': m.transferIds,
              'fileName': m.fileName,
              'fileSize': m.fileSize,
              'fileState': m.fileState,
              'fileDone': m.fileDone,
              'filePath': m.filePath,
              'fileError': m.fileError,
              'recalled': m.recalled,
            },
        ]);
        await f.parent.create(recursive: true);
        await f.writeAsString(dpapiProtect(data));
        await _restrictPerms(f);
      } catch (_) {}
    });
  }

  // 非 Windows 平台记录只是 base64 明文(见 dpapi.dart),至少把文件权限收紧到仅本人可读。
  static Future<void> _restrictPerms(File f) async {
    if (Platform.isWindows) return;
    try {
      await Process.run('chmod', ['600', f.path]);
    } catch (_) {}
  }

  void clearChatHistory() {
    chatMessages = [];
    _histTimer?.cancel();
    try {
      _historyFile(_roomCodeNorm())?.deleteSync();
    } catch (_) {}
    notifyListeners();
  }

  // ---- 托盘与拖拽(由外壳接线进来) ----
  void onTrayVisibilityChanged(bool hidden) {
    trayHidden = hidden;
    notifyListeners();
  }

  void onFilesDropped(List<String> paths) {
    if (!inRoom) return;
    for (final p in paths) {
      unawaited(_sendDroppedFile(p));
    }
  }

  Future<void> _sendDroppedFile(String path) async {
    try {
      final st = await FileStat.stat(path);
      // 文件夹也收:核心侧会打成 zip 按单个文件发送。
      if (st.type != FileSystemEntityType.file && st.type != FileSystemEntityType.directory) return;
    } catch (_) {
      return;
    }
    if (chatDropTarget.isEmpty) {
      await sendFileToAllChat(path);
    } else {
      await sendFileChat(path, toIP: chatDropTarget);
    }
  }

  void _notify(String title, String body) {
    notifier?.call(title, body);
  }

  TransferTask? _transferOf(String id) {
    for (final t in transfers) {
      if (t.id == id) return t;
    }
    return null;
  }

  void _addTransfer(TransferTask t) {
    transfers.insert(0, t);
    // 记录上限:优先淘汰最旧的已结束项,不动进行中的传输。
    if (transfers.length > 60) {
      for (var i = transfers.length - 1; i >= 0 && transfers.length > 60; i--) {
        if (transfers[i].finished) transfers.removeAt(i);
      }
    }
  }

  // 事件可能先于发送应答到达(接收方已在等),缺任务时按事件字段补建。
  TransferTask _adoptTransfer(String id, Map<String, dynamic> msg) {
    final t = TransferTask(
      id: id,
      peer: (msg['peer'] as String?) ?? '',
      name: (msg['file'] as String?) ?? '',
      size: (msg['size'] as num?)?.toInt() ?? 0,
      incoming: msg['incoming'] == true,
    );
    _addTransfer(t);
    return t;
  }

  void _applyTransferEvent(String name, Map<String, dynamic> msg) {
    if (!inRoom) return; // 离房后迟到的进度事件不再进列表
    final id = (msg['transfer'] as String?) ?? '';
    if (id.isEmpty) return;
    switch (name) {
      case 'file-offer':
        if (_transferOf(id) == null) {
          final task = TransferTask(
            id: id,
            peer: (msg['peer'] as String?) ?? '',
            name: (msg['file'] as String?) ?? '',
            size: (msg['size'] as num?)?.toInt() ?? 0,
            incoming: true,
            phase: TransferPhase.offer,
          );
          _addTransfer(task);
          if (blockedIPs.contains(task.peer)) {
            unawaited(rejectTransfer(task)); // 拉黑者来文件:直接拒绝,不上屏不计数
          } else {
            _appendFileBubble(
              fromIP: task.peer,
              toIP: selfIp ?? '',
              transferIds: [id],
              fileName: task.name,
              fileSize: task.size,
              incoming: true,
            );
          }
        }
      case 'file-progress':
        final t = _transferOf(id) ?? _adoptTransfer(id, msg);
        t.done = (msg['done'] as num?)?.toInt() ?? t.done;
        if (t.phase == TransferPhase.offer) t.phase = TransferPhase.active;
        _syncFileBubbles(id, state: 'active', done: t.done);
      case 'file-done':
        final t = _transferOf(id) ?? _adoptTransfer(id, msg);
        t.done = (msg['done'] as num?)?.toInt() ?? t.size;
        t.ok = msg['ok'] == true;
        final err = (msg['error'] as String?) ?? '';
        t.error = err.isEmpty ? null : err;
        final path = (msg['path'] as String?) ?? '';
        if (path.isNotEmpty) t.path = path;
        t.phase = t.ok ? TransferPhase.done : TransferPhase.failed;
        _syncFileBubbles(
          id,
          state: t.ok ? 'done' : 'failed',
          done: t.done,
          path: t.path ?? path,
          error: t.error ?? '',
        );
    }
  }

  String _baseName(String path) {
    final i = path.lastIndexOf(RegExp(r'[\\/]'));
    return i < 0 ? path : path.substring(i + 1);
  }

  // ---- IPC 消息分流 ----
  void _onMessage(Map<String, dynamic> msg) {
    final type = (msg['type'] as String?) ?? '';
    final id = (msg['id'] as String?) ?? '';
    switch (type) {
      case 'ok':
        final state = (msg['state'] as String?) ?? '';
        if (state == 'idle') {
          _setRoom(RoomState.idle);
        } else {
          _applyRoomFields(msg);
        }
      case 'err':
        if (id.isNotEmpty && id == _lastJoinId) {
          final message = (msg['message'] as String?) ?? '加入失败';
          if (_joinFromDiscovery) {
            discoverError = message;
          } else {
            joinError = message;
            joinLog = [...joinLog.where((l) => l.kind != LogKind.run), JoinLine(LogKind.err, message)];
          }
          _joinFromDiscovery = false;
          joiningCode = null;
          room = RoomState.idle;
          _lastJoinId = '';
          reportPermissionError(message, retryKind: 'join');
        } else if (id.isNotEmpty && id == _lastHostId) {
          // 开房失败错误已由 createRoom 的首应答路径给出,这里只兜底
          room = RoomState.idle;
          reportPermissionError((msg['message'] as String?) ?? '', retryKind: 'create');
        }
      case 'status':
        final state = (msg['state'] as String?) ?? 'idle';
        _setRoom(RoomState.values.firstWhere((r) => r.name == state, orElse: () => RoomState.idle));
        _applyRoomFields(msg);
      case 'members':
        members = ((msg['list'] as List<dynamic>?) ?? []).cast<Map<String, dynamic>>();
        notifyListeners();
      case 'event':
        final name = (msg['name'] as String?) ?? '';
        if (name == 'room-up') {
          _applyRoomFields(msg);
          room = RoomState.joined;
          _lastJoinId = '';
          _joinFromDiscovery = false;
          joiningCode = null;
          discoverError = null;
          joinLog = [
            ...joinLog.where((l) => l.kind != LogKind.run && l.kind != LogKind.err),
            JoinLine(LogKind.ok, langs.t('log.joined', {'ip': selfIp ?? '—'})),
          ];
        } else if (name == 'room-down') {
          final message = (msg['message'] as String?) ?? '';
          _setRoom(RoomState.idle);
          if (message.isNotEmpty) joinError = message;
          if (message.contains('移出')) _clearSavedSession(); // 被踢出后不再自动重进
          reportPermissionError(message);
        } else if (name == 'discovered') {
          discovered = ((msg['rooms'] as List<dynamic>?) ?? []).cast<Map<String, dynamic>>();
        } else if (name == 'member-kicked') {
          final newCode = (msg['code'] as String?) ?? '';
          if (newCode.isNotEmpty) code = newCode;
          unawaited(refreshMembers());
        } else if (name == 'chat-msg') {
          applyChatMessage(msg);
        } else if (name == 'call-state') {
          applyCallState(msg);
        } else if (name == 'screen-state') {
          applyScreenState(msg);
        } else if (name == 'screen-frame') {
          applyScreenFrame(msg);
        } else if (name == 'music-state') {
          applyMusicState(msg);
        } else if (name == 'roster') {
          roster = ((msg['list'] as List<dynamic>?) ?? []).cast<Map<String, dynamic>>();
        } else if (name == 'join-request') {
          final pub = (msg['pub'] as String?) ?? '';
          if (pub.isNotEmpty && !pendingApprovals.any((p) => p['pub'] == pub)) {
            pendingApprovals = [
              ...pendingApprovals,
              {'pub': pub, 'name': (msg['peerName'] as String?) ?? pub},
            ];
          }
        } else if (name == 'members-changed') {
          unawaited(refreshMembers());
        } else if (name == 'voice-channel') {
          final joinedIp = (msg['joined'] as String?) ?? '';
          final leftIp = (msg['left'] as String?) ?? '';
          final list = msg['members'];
          if (list is List) {
            voiceMembers = list.map((e) => e.toString()).toSet();
          }
          if (joinedIp.isNotEmpty) voiceMembers.add(joinedIp);
          if (leftIp.isNotEmpty) voiceMembers.remove(leftIp);
          if (joinedIp.isNotEmpty && joinedIp == (selfIp ?? '')) voiceChannel = true;
          if (leftIp.isNotEmpty && leftIp == (selfIp ?? '')) {
            voiceChannel = false;
            voiceMembers = {};
            speakingIPs = {};
            voiceLevels = {};
            selfLevel = 0;
          }
        } else if (name == 'chat-recall') {
          applyChatRecall((msg['id'] as String?) ?? '', (msg['from'] as String?) ?? '');
        } else if (name == 'file-offer' || name == 'file-progress' || name == 'file-done') {
          _applyTransferEvent(name, msg);
        }
      case 'env':
        admin = msg['admin'] == true;
        canElevate = msg['canElevate'] == true;
      case 'core-exit':
        // 提权交接期间,或新核心已接管时,旧连接的退出事件不再影响状态。
        if (!_elevating && !bridge.running) {
          bridgeReady = false;
          admin = null;
          canElevate = false;
          bridgeProblem = (msg['message'] as String?) ?? '核心进程已退出';
          _setRoom(RoomState.idle);
        }
    }
    notifyListeners();
  }

  void _applyRoomFields(Map<String, dynamic> fields) {
    final codeField = fields['code'] as String?;
    final self = fields['self'] as String?;
    final host = fields['host'] as String?;
    final state = fields['state'] as String?;
    if (state != null && state.isNotEmpty) {
      room = RoomState.values.firstWhere((r) => r.name == state, orElse: () => room);
    }
    if (codeField != null && codeField.isNotEmpty) code = codeField;
    if (self != null && self.isNotEmpty) selfIp = _ipOnly(self);
    if (host != null && host.isNotEmpty) hostName = host;
    final lanField = fields['lan'];
    if (lanField is List) {
      lanAddrs = lanField.whereType<String>().toList();
    }
    if (inRoom) {
      _maybeSaveSession();
      final norm = _roomCodeNorm();
      if (norm.isNotEmpty && _historyRoomKey != norm) {
        _historyRoomKey = norm;
        _loadChatHistory(norm);
      }
    }
  }

  void _setRoom(RoomState s) {
    room = s;
    if (s == RoomState.idle) {
      code = null;
      selfIp = null;
      hostName = null;
      members = [];
      transfers = [];
      chatMessages = [];
      unreadChat = 0;
      blockedIPs.clear();
      pendingApprovals = [];
      requireApproval = false;
      voiceChannel = false;
      voiceMembers = {};
      speakingIPs = {};
      voiceLevels = {};
      selfLevel = 0;
      latencyHistory = {};
      _historyRoomKey = null;
      roster = [];
      latencies = {};
      callPhase = 'idle';
      callPeerIP = null;
      callPeerName = null;
      callEndReason = null;
      callError = null;
      callMuted = false;
      callStartedAt = null;
      screenState = 'idle';
      screenPeerIP = null;
      screenPeerName = null;
      screenEndReason = null;
      screenError = null;
      screenFrame = null;
      musicState = 'idle';
      musicPeerIP = null;
      musicPeerName = null;
      musicTitle = null;
      musicEndReason = null;
      musicError = null;
      musicMuted = false;
      joinLog = [];
      joinError = null;
      discovered = [];
      joiningCode = null;
      _joinFromDiscovery = false;
      _joinPending = false;
      _lastJoinId = '';
      _lastHostId = '';
      lanAddrs = [];
      publicAddr = null;
      stunRunning = false;
      stunError = null;
      _stunSeq++;
    }
  }

  // ---- 工具 ----
  // 'K7Q2M9XD' → 'K7Q2 M9XD';已带空格或连字符的输入先归一。
  String _displayOf(String raw) {
    final b = StringBuffer();
    for (final r in raw.runes) {
      final ch = String.fromCharCode(r).toUpperCase();
      final ok = (r >= 0x30 && r <= 0x39) || (r >= 0x41 && r <= 0x5A) || (r >= 0x61 && r <= 0x7A);
      if (ok) b.write(ch);
    }
    final s = b.toString();
    if (s.length <= 4) return s;
    return '${s.substring(0, 4)} ${s.substring(4)}';
  }

  // 与核心信标里的房间码同形:去掉展示用空格。
  String _normalized(String raw) => _displayOf(raw).replaceAll(' ', '');

  // 房主地址缺省端口时补默认端口。
  String _peerWithPort(String peer) {
    final p = peer.trim();
    if (p.contains(':')) return p;
    return '$p:${prefs.port}';
  }

  // '10.66.7.2/24' → '10.66.7.2'
  String _ipOnly(String cidr) {
    final i = cidr.indexOf('/');
    return i == -1 ? cidr : cidr.substring(0, i);
  }

  // 在房人数:主机侧名册不含房主,补上自己;成员侧名册只有房主一行。
  int get memberCount {    switch (room) {
      case RoomState.hosting:
        return members.length + 1;
      case RoomState.joined:
        return members.length + 1; // 房主一行 + 自己
      default:
        return 0;
    }
  }

  // 房主行地址:成员侧核心不报主机房间内地址,按段首地址惯例推导。
  String get hostAddr {
    if (room != RoomState.joined) return '—';
    final ip = selfIp ?? '';
    final parts = ip.split('.');
    if (parts.length == 4) {
      return '${parts[0]}.${parts[1]}.${parts[2]}.1';
    }
    return '—';
  }

  // 邀请里带的地址:优先公网映射;没有公网时用第一个局域网地址。
  String? get invitePeer {
    if (publicAddr != null && publicAddr!.isNotEmpty) return publicAddr;
    if (lanAddrs.isNotEmpty) return lanAddrs.first;
    return null;
  }

  int? get publicPort {
    final a = publicAddr;
    if (a == null) return null;
    final i = a.lastIndexOf(':');
    if (i < 0) return null;
    return int.tryParse(a.substring(i + 1));
  }

  bool get inRoom => room == RoomState.hosting || room == RoomState.joined;

  // 某一间发现房是否正在加入:只让被点的那张卡显示进度。
  bool isFoundJoining(String code) => room == RoomState.joining && joiningCode == code;

  // 沿树下发 AppState 的轻量 Provider 的取用口。
  static AppState of(BuildContext context) =>
      context.dependOnInheritedWidgetOfExactType<AppStateScope>()!.notifier!;
}

class AppStateScope extends InheritedNotifier<AppState> {
  const AppStateScope({super.key, required AppState notifier, required super.child})
      : super(notifier: notifier);
}
