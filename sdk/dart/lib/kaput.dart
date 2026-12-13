/// Reports the errors a Dart or Flutter program runs into to a kaput server
/// (`POST /v1/reports` of its `openapi.yaml`).
///
/// ```dart
/// final kaput = Kaput(Uri.parse('https://errors.example.com'), version: '1.2.0', build: commit);
/// FlutterError.onError = (details) => kaput.report(details.exception, details.stack, handled: false);
/// PlatformDispatcher.instance.onError = (error, stack) {
///   kaput.report(error, stack, handled: false);
///   return true;
/// };
/// ```
///
/// It sends nothing that says who runs the program: no ID of the install or the person. What an
/// error's message may say of them is the program's to cut out, with [Kaput.scrub].
library;

import 'dart:async';
import 'dart:convert';

import 'package:http/http.dart' as http;

import 'src/gen/models.dart';
import 'src/platform_io.dart' if (dart.library.js_interop) 'src/platform_web.dart' as host;

export 'src/gen/models.dart' show Kind;

/// What the server takes of each field (`ReportedError` and `Report` in its openapi.yaml, which
/// `src/gen/models.dart` is generated from).
const _mostAtOnce = 20;
const _typeLength = 100;
const _messageLength = 500;
const _placeLength = 200;
const _stackLength = 16000;
const _contextLength = 16000;

/// Sends errors to a kaput server: the same one many times as one with a count, and not more
/// often than [apart].
final class Kaput {
  Kaput(
    this.server, {
    this.source = 'app',
    String? platform,
    this.version,
    this.build,
    String? system,
    http.Client? client,
    this.allowed = _always,
    this.scrub = firstLine,
    this.gather = const Duration(seconds: 5),
    this.apart = const Duration(minutes: 1),
    this.mostWaiting = 60,
  }) : platform = platform ?? host.platform,
       system = system ?? host.system,
       _client = client ?? http.Client(),
       _ownsClient = client == null;

  /// The server's origin, such as `https://errors.example.com`.
  final Uri server;

  /// Which part of the product this is.
  final String source;

  /// One of macos, windows, linux, ios, android, web.
  final String platform;

  /// The program's version, such as `1.2.0`. Set it once known, before the first report goes.
  String? version;

  /// The build's ID, as its CI gave it to `kaput build`, such as its commit.
  String? build;

  /// The system it runs on, such as `iOS 19.2`.
  final String? system;

  /// Whether reports may go, now: asked for every error and again before sending.
  final bool Function() allowed;

  /// Cuts out of a message, and of a place, what could say who runs the program or what they do
  /// with it. The default keeps the first line.
  final String Function(String text) scrub;

  /// Errors wait this long for others to go with them.
  final Duration gather;

  /// Reports go no closer together than this.
  final Duration apart;

  /// How many different errors wait at most; more are dropped.
  final int mostWaiting;

  final http.Client _client;
  final bool _ownsClient;

  /// What waits to be sent, by what tells one error from another, oldest first.
  final _waiting = <String, _Waiting>{};
  Timer? _timer;
  DateTime? _sent;
  bool _closed = false;

  /// Reports an error.
  ///
  /// [kind] distinguishes errors, crashes, and hangs (defaults to error). [place] says the part of
  /// the program that ran into it and what it was doing. [handled] is false for an error nothing
  /// caught. [type] is the error's kind when its runtime type's name isn't it (a build may shorten
  /// the name to nothing readable). [message] is what to say of it in place of its own text,
  /// already fit to send: [scrub] leaves it alone. [context] attaches a structured diagnostic
  /// snapshot (up to 16 KiB as JSON), carrying nothing that identifies a person.
  void report(
    Object error,
    StackTrace? stack, {
    Kind? kind,
    String? place,
    bool handled = true,
    String? type,
    String? message,
    Map<String, Object?>? context,
  }) {
    if (_closed || !allowed()) return;
    final errorType = _cut(type ?? '${error.runtimeType}', _typeLength);
    final said = message ?? scrub('$error');
    final effectiveKind = kind == Kind.error ? null : kind;
    final cleanContext = _boundContext(context);
    final waiting = _Waiting(
      kind: effectiveKind,
      type: errorType.isEmpty ? 'Error' : errorType,
      // A kind alone is the whole message of many errors.
      message: said.isEmpty || said == errorType ? null : _cut(said, _messageLength),
      place: place == null ? null : _cut(scrub(place), _placeLength),
      stack: stack == null ? null : _cut(_frames(stack), _stackLength),
      handled: handled,
      context: cleanContext,
    );
    final key = '${waiting.kind?.toJson() ?? ''}\n${waiting.type}\n${waiting.place}\n${waiting.message}\n${waiting.handled}';
    final before = _waiting[key];
    if (before != null) {
      before.count++;
      if (cleanContext != null) before.context = cleanContext;
    } else if (_waiting.length < mostWaiting) {
      _waiting[key] = waiting;
    }
    _schedule();
  }

  void _schedule() {
    if (_timer != null || _waiting.isEmpty || _closed) return;
    final next = switch (_sent) {
      null => gather,
      final sent => apart - DateTime.now().difference(sent),
    };
    _timer = Timer(next < gather ? gather : next, () {
      _timer = null;
      unawaited(flush());
    });
  }

  /// Sends what waits, now. A report that can't go is dropped.
  Future<void> flush() async {
    _timer?.cancel();
    _timer = null;
    // Turned off meanwhile: nothing of it goes.
    if (!allowed()) return _waiting.clear();
    if (_waiting.isEmpty) return;
    final keys = _waiting.keys.take(_mostAtOnce).toList();
    final errors = [for (final key in keys) _waiting.remove(key)!.reported];
    _sent = DateTime.now();
    try {
      await _client
          .post(
            server.resolve('/v1/reports'),
            headers: const {'content-type': 'application/json'},
            body: jsonEncode(
              Report(
                source: source,
                platform: Platform.fromJson(platform),
                version: switch (version) {
                  null => null,
                  final version => _cut(version, 40),
                },
                build: switch (build) {
                  null => null,
                  final build => _cut(build, 64),
                },
                system: switch (system) {
                  null => null,
                  final system => _cut(system, 60),
                },
                errors: errors,
              ),
            ),
          )
          .timeout(const Duration(seconds: 30));
    } catch (_) {
      // Lost: reporting errors must never be one.
    }
    _schedule();
  }

  /// Sends what waits and stops.
  Future<void> close() async {
    await flush();
    _closed = true;
    _timer?.cancel();
    if (_ownsClient) _client.close();
  }
}

bool _always() => true;

/// [text]'s first line.
String firstLine(String text) => text.split('\n').first.trim();

final class _Waiting {
  _Waiting({this.kind, required this.type, this.message, this.place, this.stack, required this.handled, this.context});

  final Kind? kind;
  final String type;
  final String? message;
  final String? place;
  final String? stack;
  final bool handled;
  Map<String, Object?>? context;
  int count = 1;

  ReportedError get reported => ReportedError(
    kind: kind,
    type: type,
    message: message,
    place: place,
    stack: stack,
    handled: handled ? null : false,
    count: count > 1 ? count : null,
    context: context,
  );
}

/// Ensures [context] encodes to a JSON object within [_contextLength] UTF-8 bytes so reporting
/// never fails validation.
Map<String, Object?>? _boundContext(Map<String, Object?>? context) {
  if (context == null || context.isEmpty) return null;
  final clean = _jsonObject(context);
  if (clean.isEmpty) return null;
  if (utf8.encode(jsonEncode(clean)).length <= _contextLength) return clean;
  // Drop oldest items from trailing list fields (such as event logs) first to preserve state.
  for (final key in clean.keys.toList()) {
    final value = clean[key];
    if (value is! List || value.isEmpty) continue;
    final trimmed = List<Object?>.of(value);
    while (trimmed.isNotEmpty) {
      trimmed.removeAt(0);
      clean[key] = trimmed;
      if (utf8.encode(jsonEncode(clean)).length <= _contextLength) return clean;
    }
  }
  final fitted = <String, Object?>{};
  for (final entry in clean.entries) {
    fitted[entry.key] = entry.value;
    if (utf8.encode(jsonEncode(fitted)).length > _contextLength) {
      fitted.remove(entry.key);
    }
  }
  return fitted.isEmpty ? null : fitted;
}

Map<String, Object?> _jsonObject(Map<String, Object?> map) {
  final out = <String, Object?>{};
  for (final entry in map.entries) {
    final value = _jsonValue(entry.value);
    if (value != null) out[entry.key] = value;
  }
  return out;
}

Object? _jsonValue(Object? value) => switch (value) {
  null || bool() || int() || String() => value,
  double() => value.isFinite ? value : null,
  Map() => _jsonObject({for (final entry in value.entries) '${entry.key}': entry.value}),
  Iterable() => [for (final item in value) _jsonValue(item)],
  _ => '$value',
};

String _cut(String text, int length) => text.length <= length ? text : '${text.substring(0, length - 1)}…';

/// The stack's frames, with no link's query: a page's address may say what its reader looks at.
String _frames(StackTrace stack) => stack.toString().trimRight().split('\n').take(64).map((line) => line.replaceAllMapped(_query, (m) => '${m[1]}?…')).join('\n');

final _query = RegExp(r'''(\bhttps?://[^\s?"'<>]+)\?[^\s"'<>]*''');
