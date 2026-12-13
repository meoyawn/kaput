import 'dart:io';

/// The platform this program runs on, as crashjar names it, and its system's version.
String get platform => Platform.operatingSystem;

String? get system => switch (Platform.operatingSystem) {
  'ios' => 'iOS ${_short(Platform.operatingSystemVersion)}',
  'macos' => 'macOS ${_short(Platform.operatingSystemVersion)}',
  'android' => 'Android',
  'windows' => 'Windows',
  'linux' => 'Linux',
  _ => null,
};

/// "Version 15.2 (Build 24C101)" is "15.2".
String _short(String version) => RegExp(r'\d+(\.\d+)*').firstMatch(version)?.group(0) ?? version;
