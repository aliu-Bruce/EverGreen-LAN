// 聊天页:群聊与私聊同一入口,文件直接在对话里收发(QQ 式)。
// 目标下拉切会话:全部成员 = 群聊;选某成员 = 与他私聊(含文件往来)。
import 'dart:async';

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
  final _searchCtrl = TextEditingController();
  String _toIP = '';
  String _query = '';
  bool _searchOpen = false;
  Timer? _speakTimer;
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
    // 说话指示轮询:频道开启时每 400ms 拉一次发声列表。
    _speakTimer = Timer.periodic(const Duration(milliseconds: 400), (_) {
      final app = _appRef;
      if (!mounted || app == null || !app.voiceChannel) return;
      app.refreshSpeaking();
      if (mounted) setState(() {});
    });
  }

  @override
  void dispose() {
    _speakTimer?.cancel();
    _appRef?.chatPageActive = false;
    _appRef?.chatDropTarget = '';
    _ctrl.dispose();
    _searchCtrl.dispose();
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

  Future<void> _pickAndSendFolder(AppState app, String toIP) async {
    try {
      final path = await app.pickFolder();
      if (path == null || !mounted) return;
      final err = toIP.isEmpty
          ? await app.sendFileToAllChat(path)
          : await app.sendFileChat(path, toIP: toIP);
      if (err != null && mounted) _showError(err);
    } on IpcError catch (e) {
      if (mounted) _showError(e.message);
    }
  }

  // 回形针:先选发单个文件还是整个文件夹(文件夹由核心打包成 zip 发送)。
  void _showSendChoice(AppState app, String toIP) {
    final t = (String k) => app.langs.t(k);
    final c = Eg.of(context).c;
    showDialog<void>(
      context: context,
      builder: (dialogContext) => EgSkinDialog(
        title: t('tr.pickTitle'),
        child: Text(t('chat.pickChoiceBody'), style: egText(c, size: 13, color: c.muted, height: 1.6)),
        actions: [
          EgButton(label: t('btn.close'), small: true, onPressed: () => Navigator.of(dialogContext).pop()),
          EgButton(
            label: t('chat.sendFolder'),
            small: true,
            onPressed: () {
              Navigator.of(dialogContext).pop();
              _pickAndSendFolder(app, toIP);
            },
          ),
          EgButton(
            label: t('chat.sendFile'),
            kind: EgBtnKind.primary,
            small: true,
            onPressed: () {
              Navigator.of(dialogContext).pop();
              _pickAndSendFile(app, toIP);
            },
          ),
        ],
      ),
    );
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

  Widget _headerSeat(EgColors c, IconData icon, String tip, {bool active = false, VoidCallback? onTap}) {
    return Tooltip(
      message: tip,
      child: MouseRegion(
        cursor: onTap == null ? MouseCursor.defer : SystemMouseCursors.click,
        child: GestureDetector(
          onTap: onTap,
          child: EgSeat(
            icon: icon,
            size: 44,
            iconSize: 22,
            seatColor: active ? c.accDim : c.panel2,
            iconColor: active ? c.acc : c.muted,
            fill: active ? 1 : 0,
          ),
        ),
      ),
    );
  }

  void _confirmClearHistory(AppState app, EgColors c) {
    final t = (String k) => app.langs.t(k);
    showDialog<void>(
      context: context,
      builder: (dialogContext) => EgSkinDialog(
        title: t('chat.clearHistory'),
        child: Text(t('chat.clearHistoryBody'), style: egText(c, size: 13, color: c.muted, height: 1.6)),
        actions: [
          EgButton(label: t('btn.close'), small: true, onPressed: () => Navigator.of(dialogContext).pop()),
          EgButton(
            label: t('chat.clearHistory'),
            kind: EgBtnKind.danger,
            small: true,
            onPressed: () {
              Navigator.of(dialogContext).pop();
              app.clearChatHistory();
            },
          ),
        ],
      ),
    );
  }

  void _confirmRecall(AppState app, EgColors c, ChatMessage m) {
    final t = (String k) => app.langs.t(k);
    if (DateTime.now().millisecondsSinceEpoch - m.ts > 120000) {
      _showError(t('chat.recallExpired'));
      return;
    }
    showDialog<void>(
      context: context,
      builder: (dialogContext) => EgSkinDialog(
        title: t('chat.recall'),
        child: Text(m.text, style: egText(c, size: 13, color: c.text, height: 1.6)),
        actions: [
          EgButton(label: t('btn.close'), small: true, onPressed: () => Navigator.of(dialogContext).pop()),
          EgButton(
            label: t('chat.recall'),
            kind: EgBtnKind.primary,
            small: true,
            onPressed: () {
              Navigator.of(dialogContext).pop();
              app.recallMessage(m);
            },
          ),
        ],
      ),
    );
  }

  // 群语音频道条:加入/离开 + 成员筹码(说话亮点)。
  Widget _channelBar(AppState app, EgColors c) {
    final t = (String k, [Map<String, Object?>? vars]) => app.langs.t(k, vars);
    final inChan = app.voiceChannel;
    final members = app.voiceMembers.toList()..sort();
    return EgPanel(
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 12),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Row(
              children: [
                Tooltip(
                  message: inChan ? (app.callMuted ? t('call.unmute') : t('call.mute')) : t('call.channel'),
                  child: MouseRegion(
                    cursor: inChan ? SystemMouseCursors.click : MouseCursor.defer,
                    child: GestureDetector(
                      onTap: inChan ? () => app.setCallMuted(!app.callMuted) : null,
                      child: EgSeat(
                        icon: (inChan && app.callMuted) ? Symbols.mic_off_rounded : Symbols.mic_rounded,
                        size: 38,
                        iconSize: 20,
                        seatColor: (inChan && app.callMuted) ? c.badDim : (inChan ? c.accDim : c.panel2),
                        iconColor: (inChan && app.callMuted) ? c.bad : (inChan ? c.acc : c.muted),
                        fill: inChan && !app.callMuted ? 1 : 0,
                      ),
                    ),
                  ),
                ),
                if (inChan) ...[
                  const SizedBox(width: 8),
                  EgLevelBar(level: app.selfLevel, height: 38),
                ],
                const SizedBox(width: 12),
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Text(t('call.channel'), style: egText(c, size: 13.5, weight: FontWeight.w600)),
                      Text(
                        inChan ? '${members.length}' : t('call.channelJoin'),
                        style: egText(c, size: 11.5, color: c.muted),
                      ),
                    ],
                  ),
                ),
                EgButton(
                  label: inChan ? t('call.channelLeave') : t('call.channelJoin'),
                  kind: inChan ? EgBtnKind.danger : EgBtnKind.primary,
                  small: true,
                  onPressed: app.toggleVoiceChannel,
                ),
              ],
            ),
            if (inChan && members.isNotEmpty) ...[
              const SizedBox(height: 10),
              Wrap(
                spacing: 6,
                runSpacing: 6,
                children: [
                  for (final ip in members)
                    Container(
                      padding: const EdgeInsets.symmetric(horizontal: 9, vertical: 4),
                      decoration: BoxDecoration(color: c.panel2, borderRadius: BorderRadius.circular(c.r(12))),
                      child: Row(
                        mainAxisSize: MainAxisSize.min,
                        children: [
                          Container(
                            width: 7,
                            height: 7,
                            decoration: BoxDecoration(
                              shape: BoxShape.circle,
                              color: app.speakingIPs.contains(ip) ? c.acc : c.faint,
                            ),
                          ),
                          const SizedBox(width: 5),
                          Column(
                            crossAxisAlignment: CrossAxisAlignment.start,
                            mainAxisSize: MainAxisSize.min,
                            children: [
                              Text(app.peerLabel(ip), style: egText(c, size: 11.5, color: c.muted)),
                              const SizedBox(height: 3),
                              SizedBox(
                                width: 44,
                                height: 3,
                                child: ClipRRect(
                                  borderRadius: BorderRadius.circular(99),
                                  child: Stack(
                                    children: [
                                      Positioned.fill(child: ColoredBox(color: c.line2.withValues(alpha: 0.5))),
                                      Align(
                                        alignment: Alignment.centerLeft,
                                        child: FractionallySizedBox(
                                          widthFactor: (app.voiceLevels[ip] ?? 0).clamp(0.0, 1.0),
                                          child: ColoredBox(color: app.speakingIPs.contains(ip) ? c.acc : c.faint),
                                        ),
                                      ),
                                    ],
                                  ),
                                ),
                              ),
                            ],
                          ),
                        ],
                      ),
                    ),
                ],
              ),
            ],
          ],
        ),
      ),
    );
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
    app.chatDropTarget = effectiveTo; // 同步给拖拽投递(文件拖到窗口发给此会话)
    final selfIp = app.selfIp ?? '';
    final q = _query.trim().toLowerCase();
    final messages = app.chatMessages.where((m) {
      if (!_visible(m, selfIp, effectiveTo)) return false;
      if (q.isEmpty) return true;
      return m.text.toLowerCase().contains(q) || m.fileName.toLowerCase().contains(q);
    }).toList();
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
            if (app.inRoom) ...[
              const SizedBox(width: 10),
              _headerSeat(c, Symbols.search_rounded, t('chat.search'), active: _searchOpen, onTap: () => setState(() => _searchOpen = !_searchOpen)),
              const SizedBox(width: 10),
              _headerSeat(c, Symbols.delete_sweep_rounded, t('chat.clearHistory'), onTap: () => _confirmClearHistory(app, c)),
            ],
          ],
        ),
        if (_searchOpen && app.inRoom)
          Padding(
            padding: const EdgeInsets.only(top: 14),
            child: EgInput(
              controller: _searchCtrl,
              width: 280,
              hint: t('chat.search'),
              onChanged: (v) => setState(() => _query = v),
            ),
          ),
        if (app.inRoom) ...[
          const SizedBox(height: 14),
          _channelBar(app, c),
        ],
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
                            onTap: () => _showSendChoice(app, effectiveTo),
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
    if (m.recalled) {
      return Align(
        alignment: mine ? Alignment.centerRight : Alignment.centerLeft,
        child: Container(
          padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 8),
          decoration: BoxDecoration(color: c.panel2, borderRadius: BorderRadius.circular(c.r(18))),
          child: Text(t('chat.recalled'), style: egText(c, size: 12, color: c.faint).copyWith(fontStyle: FontStyle.italic)),
        ),
      );
    }
    return Align(
      alignment: mine ? Alignment.centerRight : Alignment.centerLeft,
      child: GestureDetector(
        onLongPress: mine ? () => _confirmRecall(app, c, m) : null,
        child: Container(
        constraints: const BoxConstraints(maxWidth: 560),
        padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 10),
        decoration: BoxDecoration(
          color: mine ? c.acc : c.panel2,
          borderRadius: BorderRadius.only(
            topLeft: Radius.circular(c.r(18)),
            topRight: Radius.circular(c.r(18)),
            bottomLeft: Radius.circular(c.r(mine ? 18 : 6)),
            bottomRight: Radius.circular(c.r(mine ? 6 : 18)),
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
            decoration: BoxDecoration(color: fg.withValues(alpha: 0.18), borderRadius: BorderRadius.circular(c.r(9))),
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
            topLeft: Radius.circular(c.r(18)),
            topRight: Radius.circular(c.r(18)),
            bottomLeft: Radius.circular(c.r(mine ? 18 : 6)),
            bottomRight: Radius.circular(c.r(mine ? 6 : 18)),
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
                borderRadius: BorderRadius.circular(c.r(4)),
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
