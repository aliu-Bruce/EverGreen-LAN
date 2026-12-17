// 本地秘密保护:房间码与聊天记录文件用当前用户账户的 DPAPI 加密后落盘,
// 密文只能在本机当前用户下解密。非 Windows 平台目前只有 base64 退化(不是加密),
// 调用方必须把落盘文件权限收紧到仅本人可读;接回系统钥匙串前不要向用户承诺加密强度。
import 'dart:convert';
import 'dart:ffi';
import 'dart:io';

final DynamicLibrary _crypt32 = DynamicLibrary.open('crypt32.dll');
final DynamicLibrary _kernel32 = DynamicLibrary.open('kernel32.dll');

typedef _MallocNative = Pointer<Void> Function(UintPtr);
typedef _MallocDart = Pointer<Void> Function(int);
final _malloc = _kernel32.lookupFunction<_MallocNative, _MallocDart>('malloc');

typedef _FreeNative = Void Function(Pointer<Void>);
typedef _FreeDart = void Function(Pointer<Void>);
final _free = _kernel32.lookupFunction<_FreeNative, _FreeDart>('free');
final _localFree = _kernel32.lookupFunction<_FreeNative, _FreeDart>('LocalFree');

final class _DataBlob extends Struct {
  @Uint32()
  external int cbData;
  external Pointer<Uint8> pbData;
}

typedef _CryptFnNative = Int32 Function(
  Pointer<_DataBlob>,
  Pointer<Int16>,
  Pointer<_DataBlob>,
  Pointer<Void>,
  Pointer<Void>,
  Uint32,
  Pointer<_DataBlob>,
);
typedef _CryptFnDart = int Function(
  Pointer<_DataBlob>,
  Pointer<Int16>,
  Pointer<_DataBlob>,
  Pointer<Void>,
  Pointer<Void>,
  int,
  Pointer<_DataBlob>,
);

final _protect = _crypt32.lookupFunction<_CryptFnNative, _CryptFnDart>('CryptProtectData');
final _unprotect = _crypt32.lookupFunction<_CryptFnNative, _CryptFnDart>('CryptUnprotectData');

/// 保护一段文本,返回带前缀的 base64(DPAPI 优先,失败退明文标记)。
String dpapiProtect(String plain) {
  if (!Platform.isWindows) {
    return 'plain:${base64Encode(utf8.encode(plain))}';
  }
  try {
    final bytes = utf8.encode(plain);
    final inBlob = _malloc(sizeOf<_DataBlob>()).cast<_DataBlob>();
    final inData = _malloc(bytes.isEmpty ? 1 : bytes.length).cast<Uint8>();
    for (var i = 0; i < bytes.length; i++) {
      inData[i] = bytes[i];
    }
    inBlob.ref
      ..cbData = bytes.length
      ..pbData = inData;
    final outBlob = _malloc(sizeOf<_DataBlob>()).cast<_DataBlob>()..ref.cbData = 0;
    try {
      final ok = _protect(inBlob, nullptr, nullptr, nullptr, nullptr, 0, outBlob);
      if (ok == 0) return 'plain:${base64Encode(bytes)}';
      final out = outBlob.ref;
      final result = base64Encode(
        List<int>.generate(out.cbData, (i) => out.pbData[i]),
      );
      _localFree(out.pbData.cast());
      return 'dpapi:$result';
    } finally {
      _free(inData.cast());
      _free(inBlob.cast());
      _free(outBlob.cast());
    }
  } catch (_) {
    return 'plain:${base64Encode(utf8.encode(plain))}';
  }
}

/// 解开 [dpapiProtect] 的产物;失败返回空串。
String dpapiUnprotect(String stored) {
  if (stored.isEmpty) return '';
  if (stored.startsWith('plain:')) {
    try {
      return utf8.decode(base64Decode(stored.substring(6)));
    } catch (_) {
      return '';
    }
  }
  if (!stored.startsWith('dpapi:') || !Platform.isWindows) return '';
  try {
    final bytes = base64Decode(stored.substring(6));
    final inBlob = _malloc(sizeOf<_DataBlob>()).cast<_DataBlob>();
    final inData = _malloc(bytes.isEmpty ? 1 : bytes.length).cast<Uint8>();
    for (var i = 0; i < bytes.length; i++) {
      inData[i] = bytes[i];
    }
    inBlob.ref
      ..cbData = bytes.length
      ..pbData = inData;
    final outBlob = _malloc(sizeOf<_DataBlob>()).cast<_DataBlob>()..ref.cbData = 0;
    try {
      final ok = _unprotect(inBlob, nullptr, nullptr, nullptr, nullptr, 0, outBlob);
      if (ok == 0) return '';
      final out = outBlob.ref;
      final plain = utf8.decode(
        List<int>.generate(out.cbData, (i) => out.pbData[i]),
      );
      _localFree(out.pbData.cast());
      return plain;
    } finally {
      _free(inData.cast());
      _free(inBlob.cast());
      _free(outBlob.cast());
    }
  } catch (_) {
    return '';
  }
}
