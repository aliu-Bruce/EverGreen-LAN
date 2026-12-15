// 聊天页:群聊与私聊同一入口,文件直接在对话里收发(QQ 式)。
// 目标下拉切会话:全部成员 = 群聊;选某成员 = 与他私聊(含文件往来)。
import 'package:material_ui/material_ui.dart';

import '../core/app_state.dart';
import '../core/ipc.dart';
import '../theme.dart';
import '../widgets/eg.dart';
import '../widgets/fx.dart';
import '../widgets/symbols.dart';

class ChatPage extends StatefulWidget {
  const ChatPage({super.key});

  @override
  State<ChatPage> createState() => _ChatPageState();
}

class _ChatPageState extends State<ChatPage> {
  final _ctrl = TextEditingController();
  String _toIP = '';
  String? _busyFileId; // 正在选保存路径的报价(禁止重复点)
  AppState? _appRef;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted) return;
      final app = AppState.of(context);
      _appRef = app;
      app.chatPageActive = true;
      app.clearUnreadChat();
      app.refreshMembers();
    });
  }

  @override
  void dispose() {
    _appRef?.chatPageActive = false;
    _ctrl.dispose();
    super.dispose();
  }

  List<(String, String)> _targets(AppState app) {
    final t = (String k) => app.langs.t(k);
    final out = <(String, String)>[('', t('chat.all'))];
    void add(String ip, String name) {
      if (ip.isEmpty || ip == (app.selfIp ?? '') || out.any((e) => e.$1 == ip)) return;
      out.add((ip, name.isEmpty ? ip : name));
    }

    if (app.room == RoomState.hosting) {
      for (final m in app.members) {
        add((m['ip'] as String?) ?? '', (m['name'] as String?) ?? '');
      }
    } else if (app.room == RoomState.joined) {
      for (final r in app.roster) {
        add((r['ip'] as String?) ?? '', (r['name'] as String?) ?? '');
      }
      if (out.length == 1) {
        add(app.hostAddr, app.hostName ?? '');
      }
    }
    return out;
  }

  bool _visible(ChatMessage m, String selfIp, String toIP) {
    if (toIP.isEmpty) return m.toIP.isEmpty;
    return (m.fromIP == toIP && m.toIP == selfIp) || (m.fromIP == selfIp && m.toIP == toIP);
  }

  TransferTask? _taskOf(AppState app, String id) {
    for (final t in app.transfers) {
      if (t.id == id) return t;
    }
    return null;
  }

  void _sendText(String toIP) {
    final text = _ctrl.text.trim();
    if (text.isEmpty) return;
    _ctrl.clear();
    AppState.of(context).sendChat(toIP, text);
  }

  Future<void> _pickAndSendFile(AppState app, String toIP) async {
    try {
      final path = await app.pickFile();
      if (path == null || !mounted) return;
      final err = toIP.isEmpty
          ? await app.sendFileToAllChat(path)
          : await app.sendFileChat(path, toIP: toIP);
      if (err != null && mounted) _showError(err);
    } on IpcError catch (e) {
      if (mounted) _showError(e.message);
    }
  }

  Future<void> _acceptFile(AppState app, ChatMessage m) async {
    if (_busyFileId != null) return;
    final task = m.transferIds.isEmpty ? null : _taskOf(app, m.transferIds.first);
    if (task == null) return;
    setState(() => _busyFileId = task.id);
    try {
      final err = await app.acceptTransfer(task);
      if (err != null) {
        if (mounted) _showError(err);
      } else if (task.phase == TransferPhase.active) {
        setState(() {
          m.fileState = 'active';
          m.filePath = task.path;
        });
      }
    } finally {
      if (mounted) setState(() => _busyFileId = null);
    }
  }

  Future<void> _rejectFile(AppState app, ChatMessage m) async {
    if (_busyFileId != null) return;
    final task = m.transferIds.isEmpty ? null : _taskOf(app, m.transferIds.first);
    if (task == null) return;
    setState(() => _busyFileId = task.id);
    try {
      final err = await app.rejectTransfer(task);
      if (err != null) {
        if (mounted) _showError(err);
      } else {
        setState(() => m.fileState = 'rejected');
      }
    } finally {
      if (mounted) setState(() => _busyFileId = null);
    }
  }

  void _showError(String message) {
    ScaffoldMessenger.maybeOf(context)?.showSnackBar(SnackBar(
      content: Text(message),
      behavior: SnackBarBehavior.floating,
      duration: const Duration(seconds: 3),
    ));
  }

  @override
  Widget build(BuildContext context) {
    final app = AppState.of(context);
    final c = Eg.of(context).c;
    final t = (String k, [Map<String, Object?>? vars]) => app.langs.t(k, vars);
    final targets = _targets(app);
    final effectiveTo = targets.any((e) => e.$1 == _toIP) ? _toIP : '';
    final selfIp = app.selfIp ?? '';
    final messages = app.chatMessages.where((m) => _visible(m, selfIp, effectiveTo)).toList();
    final inThisCall = app.inCall && app.callPeerIP == effectiveTo;

    return StaggerIn(
      children: [
        Row(
          children: [
            Text(t('chat.title'), style: egDisplay(c, size: 30, letterSpacing: -0.01, height: 1.2)),
            const Spacer(),
            EgDropdown<String>(
              items: targets,
              value: effectiveTo,
              onChanged: (v) => setState(() => _toIP = v),
            ),
            if (effectiveTo.isNotEmpty && app.inRoom) ...[
              const SizedBox(width: 10),
              Tooltip(
                message: inThisCall ? t('call.hangup') : t('room.call'),
                child: MouseRegion(
                  cursor: (!app.callBusy || inThisCall) ? SystemMouseCursors.click : MouseCursor.defer,
                  child: GestureDetector(
                    onTap: !app.callBusy || inThisCall
                        ? () => inThisCall ? app.hangupCall() : app.inviteCall(effectiveTo)
                        : null,
                    child: Opacity(
                      opacity: (!app.callBusy || inThisCall) ? 1 : 0.35,
                      child: EgSeat(
                        icon: inThisCall ? Symbols.call_end_rounded : Symbols.phone_rounded,
                        size: 44,
                        iconSize: 22,
                        seatColor: inThisCall ? c.badDim : c.accDim,
                        iconColor: inThisCall ? c.bad : c.acc,
                        fill: 1,
                      ),
                    ),
                  ),
                ),
              ),
            ],
          ],
        ),
        const SizedBox(height: 18),
        if (!app.inRoom)
          EgEmptyHero(
            icon: Symbols.chat_bubble_rounded,
            title: t('room.notInRoom'),
            body: t('room.emptyBody'),
          )
        else
          EgPanel(
            child: Padding(
              padding: const EdgeInsets.all(18),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: [
                  if (messages.isEmpty)
                    Padding(
                      padding: const EdgeInsets.symmetric(vertical: 18),
                      child: Center(child: Text(t('chat.empty'), style: egText(c, size: 12.5, color: c.faint))),
                    )
                  else
                    for (final m in messages)
                      Padding(
                        padding: const EdgeInsets.only(bottom: 10),
                        child: m.isFile ? _fileBubble(c, app, m) : _textBubble(c, app, m),
                      ),
                  const SizedBox(height: 6),
                  Row(
                    children: [
                      Tooltip(
                        message: t('chat.sendFile'),
                        child: MouseRegion(
                          cursor: SystemMouseCursors.click,
                          child: GestureDetector(
                            onTap: () => _pickAndSendFile(app, effectiveTo),
                            child: EgSeat(icon: Symbols.attach_file_rounded, size: 44, iconSize: 22, fill: 1),
                          ),
                        ),
                      ),
                      const SizedBox(width: 10),
                      Expanded(
                        child: EgInput(
                          controller: _ctrl,
                          width: 300,
                          hint: t('chat.placeholder'),
                          onSubmitted: (_) => _sendText(effectiveTo),
                        ),
                      ),
                      const SizedBox(width: 10),
                      EgButton(label: t('btn.send'), kind: EgBtnKind.primary, small: true, onPressed: () => _sendText(effectiveTo)),
                    ],
                  ),
                ],
              ),
            ),
          ),
      ],
    );
  }

  Widget _textBubble(EgColors c, AppState app, ChatMessage m) {
    final t = (String k) => app.langs.t(k);
    final mine = m.fromIP == (app.selfIp ?? '');
    final fg = mine ? c.accInk : c.text;
    final name = m.fromName.isNotEmpty ? m.fromName : app.peerLabel(m.fromIP);
    return Align(
      alignment: mine ? Alignment.centerRight : Alignment.centerLeft,
      child: Container(
        constraints: const BoxConstraints(maxWidth: 560),
        padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 10),
        decoration: BoxDecoration(
          color: mine ? c.acc : c.panel2,
          borderRadius: BorderRadius.only(
            topLeft: const Radius.circular(18),
            topRight: const Radius.circular(18),
            bottomLeft: Radius.circular(mine ? 18 : 6),
            bottomRight: Radius.circular(mine ? 6 : 18),
          ),
        ),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          mainAxisSize: MainAxisSize.min,
          children: [
            _bubbleHeader(c, t, fg, name, m),
            const SizedBox(height: 4),
            SelectableText(m.text, style: egText(c, size: 13, color: fg, height: 1.45)),
          ],
        ),
      ),
    );
  }

  Widget _bubbleHeader(EgColors c, String Function(String) t, Color fg, String name, ChatMessage m) {
    return Row(
      mainAxisSize: MainAxisSize.min,
      children: [
        Text(name, style: egText(c, size: 11, color: fg.withValues(alpha: 0.75), weight: FontWeight.w600)),
        if (m.toIP.isNotEmpty && m.fromIP != (m.toIP)) ...[
          const SizedBox(width: 6),
          Container(
            padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 1),
            decoration: BoxDecoration(color: fg.withValues(alpha: 0.18), borderRadius: BorderRadius.circular(99)),
            child: Text(t('chat.private'), style: egText(c, size: 10, color: fg)),
          ),
        ],
        const SizedBox(width: 8),
        Text(_fmtTime(m.ts), style: egMono(c, size: 10.5, color: fg.withValues(alpha: 0.6))),
      ],
    );
  }

  Widget _fileBubble(EgColors c, AppState app, ChatMessage m) {
    final t = (String k) => app.langs.t(k);
    final mine = m.fromIP == (app.selfIp ?? '');
    final fg = mine ? c.accInk : c.text;
    final name = m.fromName.isNotEmpty ? m.fromName : app.peerLabel(m.fromIP);
    final total = m.fileSize * (m.transferIds.isEmpty ? 1 : m.transferIds.length);
    final progress = total <= 0 ? 0.0 : (m.fileDone / total).clamp(0.0, 1.0);
    final busy = _busyFileId != null && m.transferIds.contains(_busyFileId);

    final String statusLine;
    switch (m.fileState) {
      case 'awaiting':
        statusLine = '${app.peerLabel(m.fromIP)} · ${_fmtSize(m.fileSize)}';
      case 'done':
        statusLine = m.filePath == null || m.filePath!.isEmpty
            ? t('tr.done')
            : '${t('tr.done')} · ${m.filePath}';
      case 'failed':
        statusLine = '${t('tr.failed')}${m.fileError == null || m.fileError!.isEmpty ? '' : ': ${m.fileError}'}';
      case 'rejected':
        statusLine = t('chat.fileRejected');
      default:
        statusLine = '${_fmtSize(m.fileDone)} / ${_fmtSize(total)}';
    }

    return Align(
      alignment: mine ? Alignment.centerRight : Alignment.centerLeft,
      child: Container(
        constraints: const BoxConstraints(maxWidth: 560),
        padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 12),
        decoration: BoxDecoration(
          color: mine ? c.acc : c.panel2,
          borderRadius: BorderRadius.only(
            topLeft: const Radius.circular(18),
            topRight: const Radius.circular(18),
            bottomLeft: Radius.circular(mine ? 18 : 6),
            bottomRight: Radius.circular(mine ? 6 : 18),
          ),
        ),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          mainAxisSize: MainAxisSize.min,
          children: [
            _bubbleHeader(c, t, fg, name, m),
            const SizedBox(height: 8),
            Row(
              mainAxisSize: MainAxisSize.min,
              children: [
                EgSeat(
                  icon: Symbols.insert_drive_file_rounded,
                  size: 44,
                  iconSize: 22,
                  seatColor: fg.withValues(alpha: 0.16),
                  iconColor: fg,
                  fill: 1,
                ),
                const SizedBox(width: 12),
                Flexible(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      Text(m.fileName, style: egText(c, size: 13, color: fg, weight: FontWeight.w600), overflow: TextOverflow.ellipsis),
                      const SizedBox(height: 2),
                      Text(
                        statusLine,
                        style: egText(c, size: 11.5, color: m.fileState == 'failed' ? c.bad : fg.withValues(alpha: 0.75)),
                        overflow: TextOverflow.ellipsis,
                      ),
                    ],
                  ),
                ),
              ],
            ),
            if (m.fileState == 'active') ...[
              const SizedBox(height: 10),
              ClipRRect(
                borderRadius: BorderRadius.circular(99),
                child: SizedBox(
                  height: 8,
                  child: Stack(
                    children: [
                      Positioned.fill(child: ColoredBox(color: fg.withValues(alpha: 0.25))),
                      Align(
                        alignment: Alignment.centerLeft,
                        child: FractionallySizedBox(
                          widthFactor: progress,
                          child: ColoredBox(color: fg),
                        ),
                      ),
                    ],
                  ),
                ),
              ),
            ],
            if (m.fileState == 'awaiting' && !mine) ...[
              const SizedBox(height: 10),
              Row(
                mainAxisSize: MainAxisSize.min,
                children: [
                  EgButton(label: t('tr.reject'), kind: EgBtnKind.danger, small: true, onPressed: busy ? null : () => _rejectFile(app, m)),
                  const SizedBox(width: 8),
                  EgButton(label: t('chat.receive'), kind: EgBtnKind.primary, small: true, onPressed: busy ? null : () => _acceptFile(app, m)),
                ],
              ),
            ],
          ],
        ),
      ),
    );
  }
}

String _fmtTime(int ts) {
  if (ts <= 0) return '';
  final d = DateTime.fromMillisecondsSinceEpoch(ts);
  return '${d.hour.toString().padLeft(2, '0')}:${d.minute.toString().padLeft(2, '0')}';
}

String _fmtSize(int n) {
  if (n < 1024) return '$n B';
  if (n < 1024 * 1024) return '${(n / 1024).toStringAsFixed(1)} KB';
  if (n < 1024 * 1024 * 1024) return '${(n / (1024 * 1024)).toStringAsFixed(1)} MB';
  return '${(n / (1024 * 1024 * 1024)).toStringAsFixed(2)} GB';
}
