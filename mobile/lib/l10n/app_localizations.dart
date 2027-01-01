import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:flutter/widgets.dart';
import 'package:flutter_localizations/flutter_localizations.dart';
import 'package:intl/intl.dart' as intl;

import 'app_localizations_en.dart';
import 'app_localizations_zh.dart';

// ignore_for_file: type=lint

/// Callers can lookup localized strings with an instance of AppLocalizations
/// returned by `AppLocalizations.of(context)`.
///
/// Applications need to include `AppLocalizations.delegate()` in their app's
/// `localizationDelegates` list, and the locales they support in the app's
/// `supportedLocales` list. For example:
///
/// ```dart
/// import 'l10n/app_localizations.dart';
///
/// return MaterialApp(
///   localizationsDelegates: AppLocalizations.localizationsDelegates,
///   supportedLocales: AppLocalizations.supportedLocales,
///   home: MyApplicationHome(),
/// );
/// ```
///
/// ## Update pubspec.yaml
///
/// Please make sure to update your pubspec.yaml to include the following
/// packages:
///
/// ```yaml
/// dependencies:
///   # Internationalization support.
///   flutter_localizations:
///     sdk: flutter
///   intl: any # Use the pinned version from flutter_localizations
///
///   # Rest of dependencies
/// ```
///
/// ## iOS Applications
///
/// iOS applications define key application metadata, including supported
/// locales, in an Info.plist file that is built into the application bundle.
/// To configure the locales supported by your app, you’ll need to edit this
/// file.
///
/// First, open your project’s ios/Runner.xcworkspace Xcode workspace file.
/// Then, in the Project Navigator, open the Info.plist file under the Runner
/// project’s Runner folder.
///
/// Next, select the Information Property List item, select Add Item from the
/// Editor menu, then select Localizations from the pop-up menu.
///
/// Select and expand the newly-created Localizations item then, for each
/// locale your application supports, add a new item and select the locale
/// you wish to add from the pop-up menu in the Value field. This list should
/// be consistent with the languages listed in the AppLocalizations.supportedLocales
/// property.
abstract class AppLocalizations {
  AppLocalizations(String locale)
    : localeName = intl.Intl.canonicalizedLocale(locale.toString());

  final String localeName;

  static AppLocalizations of(BuildContext context) {
    return Localizations.of<AppLocalizations>(context, AppLocalizations)!;
  }

  static const LocalizationsDelegate<AppLocalizations> delegate =
      _AppLocalizationsDelegate();

  /// A list of this localizations delegate along with the default localizations
  /// delegates.
  ///
  /// Returns a list of localizations delegates containing this delegate along with
  /// GlobalMaterialLocalizations.delegate, GlobalCupertinoLocalizations.delegate,
  /// and GlobalWidgetsLocalizations.delegate.
  ///
  /// Additional delegates can be added by appending to this list in
  /// MaterialApp. This list does not have to be used at all if a custom list
  /// of delegates is preferred or required.
  static const List<LocalizationsDelegate<dynamic>> localizationsDelegates =
      <LocalizationsDelegate<dynamic>>[
        delegate,
        GlobalMaterialLocalizations.delegate,
        GlobalCupertinoLocalizations.delegate,
        GlobalWidgetsLocalizations.delegate,
      ];

  /// A list of this localizations delegate's supported locales.
  static const List<Locale> supportedLocales = <Locale>[
    Locale('en'),
    Locale('zh'),
  ];

  /// Chat: permission card button that allows the tool call.
  ///
  /// In en, this message translates to:
  /// **'Allow'**
  String get chatAllow;

  /// Chat: title of the permission card when the agent asks to run a tool. {tool} is the tool name.
  ///
  /// In en, this message translates to:
  /// **'Allow {tool}?'**
  String chatAllowTitle(String tool);

  /// Chat: brief notice after tapping Paste when the clipboard is empty.
  ///
  /// In en, this message translates to:
  /// **'There’s no text or image on the clipboard'**
  String get chatClipboardEmpty;

  /// Chat and Markdown: header of a code block that names no language.
  ///
  /// In en, this message translates to:
  /// **'Code'**
  String get chatCode;

  /// Chat: confirmation when the context window percentage is unknown.
  ///
  /// In en, this message translates to:
  /// **'{agent} will summarize the conversation so far to free up context.'**
  String chatCompactBodyGeneral(String agent);

  /// Chat: body of the compact-context dialog. {percent} is the used percentage, {agent} the agent name.
  ///
  /// In en, this message translates to:
  /// **'{percent}% of the context is used. {agent} will condense the conversation so far into a summary (/compact) to make room to keep going.'**
  String chatCompactBody(int percent, String agent);

  /// Chat: confirm button of the compact-context dialog.
  ///
  /// In en, this message translates to:
  /// **'Compact'**
  String get chatCompactButton;

  /// Chat: title of the dialog shown after tapping the context meter.
  ///
  /// In en, this message translates to:
  /// **'Compact Context?'**
  String get chatCompactConfirm;

  /// Chat: status line while the phone connects to the computer.
  ///
  /// In en, this message translates to:
  /// **'Connecting to the Mac…'**
  String get chatConnecting;

  /// Chat: accessibility label of the context meter in the status line.
  ///
  /// In en, this message translates to:
  /// **'{percent}% of context used'**
  String chatContextUsed(int percent);

  /// Copy the original text inside a Markdown code block.
  ///
  /// In en, this message translates to:
  /// **'Copy code'**
  String get chatCopyCode;

  /// Chat: permission card button that denies the tool call.
  ///
  /// In en, this message translates to:
  /// **'Deny'**
  String get chatDeny;

  /// Chat: tooltip of the amber dot on the agent icon.
  ///
  /// In en, this message translates to:
  /// **'Disconnected from the Mac'**
  String get chatDisconnected;

  /// Chat: button at the top of the conversation that loads older messages.
  ///
  /// In en, this message translates to:
  /// **'Earlier Messages'**
  String get chatEarlierMessages;

  /// Chat: shown in place of the message box after the session ended.
  ///
  /// In en, this message translates to:
  /// **'Session ended. Resume it from History on the Mac.'**
  String get chatEndedNote;

  /// Chat and Terminal: error when uploading an empty file.
  ///
  /// In en, this message translates to:
  /// **'The file is empty'**
  String get chatFileEmpty;

  /// Chat and Terminal: error when the computer refused to start a file upload.
  ///
  /// In en, this message translates to:
  /// **'The Mac didn’t accept this file'**
  String get chatFileNotAccepted;

  /// Chat and Terminal: error when an old computer can’t take a large upload.
  ///
  /// In en, this message translates to:
  /// **'Posse on the Mac is too old to receive a file this large. Update Posse on the Mac first.'**
  String get chatFileTooLargeForOldPosse;

  /// Chat: placeholder for an image in a message that has no path or URL.
  ///
  /// In en, this message translates to:
  /// **'Image'**
  String get chatImage;

  /// Chat: line in a just-sent message saying how many images it carries.
  ///
  /// In en, this message translates to:
  /// **'{count, plural, one {{count} image} other {{count} images}}'**
  String chatImageCount(int count);

  /// Chat and Terminal: error when uploading an empty image.
  ///
  /// In en, this message translates to:
  /// **'The image is empty'**
  String get chatImageEmpty;

  /// Chat: brief notice when the user picks more images than one message can carry.
  ///
  /// In en, this message translates to:
  /// **'Up to {count, plural, one {{count} image} other {{count} images}} at a time'**
  String chatImageLimit(int count);

  /// Chat and Terminal: error when the computer refused to start an image upload.
  ///
  /// In en, this message translates to:
  /// **'The Mac didn’t accept this image'**
  String get chatImageNotAccepted;

  /// Chat and Terminal: error when the computer returned no path for an uploaded image.
  ///
  /// In en, this message translates to:
  /// **'The Mac didn’t save this image'**
  String get chatImageNotSaved;

  /// Accessibility label of the latency reading. {ms} is the round-trip time in milliseconds.
  ///
  /// In en, this message translates to:
  /// **'Latency to the Mac: {ms} ms'**
  String chatLatencyLabel(int ms);

  /// Status line: short text next to the empty signal icon when pings time out.
  ///
  /// In en, this message translates to:
  /// **'No Response'**
  String get chatLatencyUnresponsive;

  /// Accessibility label for the host computer battery indicator when running on battery.
  ///
  /// In en, this message translates to:
  /// **'Computer battery {percent}%'**
  String chatBatteryLabel(int percent);

  /// Accessibility label for the host computer battery indicator while charging.
  ///
  /// In en, this message translates to:
  /// **'Computer battery {percent}%, charging'**
  String chatBatteryChargingLabel(int percent);

  /// Accessibility label for the host computer battery indicator when plugged into AC power and not actively charging.
  ///
  /// In en, this message translates to:
  /// **'Computer battery {percent}%, plugged in'**
  String chatBatteryPluggedLabel(int percent);

  /// Accessibility label of the latency reading when pings time out.
  ///
  /// In en, this message translates to:
  /// **'The Mac isn’t responding'**
  String get chatLatencyUnresponsiveLabel;

  /// Images & Videos: name of an item produced by code (e.g. a notebook cell) that has no file name.
  ///
  /// In en, this message translates to:
  /// **'Code output'**
  String get chatMediaCodeOutput;

  /// Images & Videos: name of an item the agent generated that has no file name.
  ///
  /// In en, this message translates to:
  /// **'Generated image'**
  String get chatMediaGenerated;

  /// Images & Videos: accessibility label of an image tile. {name} is the item name.
  ///
  /// In en, this message translates to:
  /// **'Image {name}'**
  String chatMediaImageLabel(String name);

  /// Images & Videos: section header for images and videos the agent generated.
  ///
  /// In en, this message translates to:
  /// **'Generated by Agent'**
  String get chatMediaMadeHeader;

  /// Images & Videos: empty state.
  ///
  /// In en, this message translates to:
  /// **'This session has no images or videos yet'**
  String get chatMediaNone;

  /// Images & Videos: error when the computer doesn’t support listing media.
  ///
  /// In en, this message translates to:
  /// **'Posse on the Mac is too old. Update it to see the session’s images and videos on your phone.'**
  String get chatMediaOldPosse;

  /// Images & Videos: name of an image the user pasted into the session that has no file name.
  ///
  /// In en, this message translates to:
  /// **'Pasted'**
  String get chatMediaPasted;

  /// Images & Videos: section header for images the user pasted.
  ///
  /// In en, this message translates to:
  /// **'Pasted'**
  String get chatMediaPastedHeader;

  /// Images & Videos: note under the generated section when older items are left out.
  ///
  /// In en, this message translates to:
  /// **'Showing only the {count, plural, one {most recent item} other {{count} most recent items}}'**
  String chatMediaRecentOnly(int count);

  /// Images & Videos: page title, opened from the session’s “…” menu.
  ///
  /// In en, this message translates to:
  /// **'Images & Videos'**
  String get chatMediaTitle;

  /// Images & Videos: accessibility label of a video tile. {name} is the item name.
  ///
  /// In en, this message translates to:
  /// **'Video {name}'**
  String chatMediaVideoLabel(String name);

  /// Chat: floating button that jumps to new messages below.
  ///
  /// In en, this message translates to:
  /// **'New Messages'**
  String get chatNewMessages;

  /// Chat and Terminal: error when the camera permission was denied.
  ///
  /// In en, this message translates to:
  /// **'Posse can’t use the camera. Allow camera access for Posse in Settings.'**
  String get chatNoCameraAccess;

  /// Chat and Terminal: error when the photo library permission was denied.
  ///
  /// In en, this message translates to:
  /// **'Posse can’t access your photos. Allow photo access for Posse in Settings.'**
  String get chatNoPhotoAccess;

  /// Chat: shown instead of the conversation when the agent keeps no session file.
  ///
  /// In en, this message translates to:
  /// **'This session has no transcript'**
  String get chatNoTranscript;

  /// Chat: placeholder of the free-text field under the options of a question the agent asks.
  ///
  /// In en, this message translates to:
  /// **'Other answer'**
  String get chatOtherAnswer;

  /// Chat: item in the attach sheet that pastes an image or text from the clipboard.
  ///
  /// In en, this message translates to:
  /// **'Paste from Clipboard'**
  String get chatPasteFromClipboard;

  /// Chat and Terminal: item in the attach sheet that opens the system Files app.
  ///
  /// In en, this message translates to:
  /// **'Choose from Files'**
  String get chatPickFromFiles;

  /// Chat: item in the attach sheet that opens the photo library with multiple selection.
  ///
  /// In en, this message translates to:
  /// **'Choose Photos or Videos'**
  String get chatPickFromLibraryMulti;

  /// Chat: notice when the session stream reports an error without a message.
  ///
  /// In en, this message translates to:
  /// **'Couldn’t read the session'**
  String get chatReadFailed;

  /// Chat: status line after the connection to the computer dropped.
  ///
  /// In en, this message translates to:
  /// **'Disconnected, reconnecting…'**
  String get chatReconnecting;

  /// Chat: tooltip of the × on an image attached to the message box.
  ///
  /// In en, this message translates to:
  /// **'Remove Image'**
  String get chatRemoveImage;

  /// Chat: placeholder of the message box. {agent} is the agent name, e.g. Claude.
  ///
  /// In en, this message translates to:
  /// **'Reply to {agent}'**
  String chatReplyHint(String agent);

  /// Chat: sender name above the agent’s reasoning blocks.
  ///
  /// In en, this message translates to:
  /// **'Thinking'**
  String get chatRoleReasoning;

  /// Chat: sender name above system messages.
  ///
  /// In en, this message translates to:
  /// **'System'**
  String get chatRoleSystem;

  /// Chat: sender name for tool messages; also the fallback title of a tool call with no name.
  ///
  /// In en, this message translates to:
  /// **'Tool'**
  String get chatRoleTool;

  /// Chat: sender name above the user’s own messages.
  ///
  /// In en, this message translates to:
  /// **'You'**
  String get chatRoleYou;

  /// Status line after the latency reading: the connection is direct (LAN, Tailscale, hole punching).
  ///
  /// In en, this message translates to:
  /// **'Direct'**
  String get chatRouteDirect;

  /// Status line after the latency reading: the connection goes through the relay.
  ///
  /// In en, this message translates to:
  /// **'Relay'**
  String get chatRouteRelay;

  /// Status line after the latency reading: the connection goes through built-in Tailscale with unknown path.
  ///
  /// In en, this message translates to:
  /// **'Tailscale'**
  String get chatRouteTailscale;

  /// Status line after the latency reading: the connection goes through built-in Tailscale DERP relay.
  ///
  /// In en, this message translates to:
  /// **'Tailscale Relay (DERP)'**
  String get chatRouteTailscaleDerp;

  /// Status line after the latency reading: the connection goes directly over built-in Tailscale.
  ///
  /// In en, this message translates to:
  /// **'Tailscale Direct'**
  String get chatRouteTailscaleDirect;

  /// Chat: tooltip of the send button in the message box.
  ///
  /// In en, this message translates to:
  /// **'Send'**
  String get chatSend;

  /// Chat: tooltip of the image button in the message box.
  ///
  /// In en, this message translates to:
  /// **'Send Image'**
  String get chatSendImage;

  /// Chat and Terminal: brief notice when the computer refused to write the message into the terminal.
  ///
  /// In en, this message translates to:
  /// **'Not delivered'**
  String get chatSendRefused;

  /// Chat: notice when the Mac is too old to validate which Antigravity session receives the input.
  ///
  /// In en, this message translates to:
  /// **'Update Posse on the Mac to send from Chat, or switch to Terminal.'**
  String get chatSendRequiresMacUpdate;

  /// Chat and Terminal: brief notice when it’s unknown whether the message reached the terminal.
  ///
  /// In en, this message translates to:
  /// **'Not confirmed. Check the chat before retrying.'**
  String get chatSendUnknown;

  /// Chat: status next to a message the user just sent, while it is being sent.
  ///
  /// In en, this message translates to:
  /// **'Sending…'**
  String get chatSending;

  /// Chat: status next to a message the user just sent, once the computer accepted it.
  ///
  /// In en, this message translates to:
  /// **'Sent'**
  String get chatSent;

  /// Chat: status line when the main session is idle while scheduled or background tasks remain active.
  ///
  /// In en, this message translates to:
  /// **'Background Wait'**
  String get chatStateBackground;

  /// Chat: status line when the agent finished its turn.
  ///
  /// In en, this message translates to:
  /// **'Turn Finished'**
  String get chatStateDone;

  /// Chat: status line under the session title after the session ended.
  ///
  /// In en, this message translates to:
  /// **'Session ended'**
  String get chatStateEnded;

  /// Chat: status line while the agent starts up.
  ///
  /// In en, this message translates to:
  /// **'Starting'**
  String get chatStateStarting;

  /// Chat: status line while the agent waits for agents it dispatched.
  ///
  /// In en, this message translates to:
  /// **'Waiting on Tasks'**
  String get chatStateTasks;

  /// Chat: status line while the agent runs a tool. {tool} is the tool name.
  ///
  /// In en, this message translates to:
  /// **'Using {tool}'**
  String chatStateUsingTool(String tool);

  /// Chat: status line when the agent waits for the user’s approval or answer.
  ///
  /// In en, this message translates to:
  /// **'Needs You'**
  String get chatStateWaiting;

  /// Chat: status line while the agent is working.
  ///
  /// In en, this message translates to:
  /// **'Working'**
  String get chatStateWorking;

  /// Chat: label next to the agent name while its reply is still streaming.
  ///
  /// In en, this message translates to:
  /// **'Writing'**
  String get chatStreaming;

  /// Chat: button that sends the answers to the agent’s questions.
  ///
  /// In en, this message translates to:
  /// **'Submit'**
  String get chatSubmitAnswer;

  /// Chat: item in the “…” menu that shows the session as a terminal.
  ///
  /// In en, this message translates to:
  /// **'Switch to Terminal'**
  String get chatSwitchToTerminal;

  /// Chat and Terminal: item in the attach sheet that opens the camera.
  ///
  /// In en, this message translates to:
  /// **'Take Photo'**
  String get chatTakePhoto;

  /// Chat: status line for a plain terminal session with no agent.
  ///
  /// In en, this message translates to:
  /// **'Terminal'**
  String get chatTerminal;

  /// Chat: stands in for the tool name in “Allow {tool}?” when the agent didn’t say which tool; lowercase in English.
  ///
  /// In en, this message translates to:
  /// **'this action'**
  String get chatThisAction;

  /// Chat: collapsed row summarizing consecutive tool calls; tap to expand.
  ///
  /// In en, this message translates to:
  /// **'{count, plural, one {{count} tool call} other {{count} tool calls}}'**
  String chatToolCalls(int count);

  /// Chat: title of a tool result that returned an error.
  ///
  /// In en, this message translates to:
  /// **'Tool Failed'**
  String get chatToolFailed;

  /// Skills & Tools: group header for command-line programs that are neither from Homebrew nor built in.
  ///
  /// In en, this message translates to:
  /// **'Other Commands'**
  String get chatToolsCliOther;

  /// Skills & Tools: group header for command-line programs that ship with the system.
  ///
  /// In en, this message translates to:
  /// **'Built-in'**
  String get chatToolsCliSystem;

  /// Skills & Tools: brief notice after tapping a name to copy it.
  ///
  /// In en, this message translates to:
  /// **'Copied {name}'**
  String chatToolsCopied(String name);

  /// Skills & Tools: button in the sheet showing a full command line.
  ///
  /// In en, this message translates to:
  /// **'Copy Command'**
  String get chatToolsCopyCommand;

  /// Skills & Tools: button in the sheet showing a full URL.
  ///
  /// In en, this message translates to:
  /// **'Copy URL'**
  String get chatToolsCopyUrl;

  /// Skills & Tools: empty state before the agent wrote its session file.
  ///
  /// In en, this message translates to:
  /// **'No session file yet. It appears once the agent starts a conversation.'**
  String get chatToolsNoFile;

  /// Skills & Tools: empty state of the Skills & MCP filter.
  ///
  /// In en, this message translates to:
  /// **'This session hasn’t used any skills or MCP yet'**
  String get chatToolsNoSkills;

  /// Skills & Tools: empty state of the URLs filter.
  ///
  /// In en, this message translates to:
  /// **'This session hasn’t visited any URLs yet'**
  String get chatToolsNoWeb;

  /// Skills & Tools: empty state.
  ///
  /// In en, this message translates to:
  /// **'This session hasn’t used any skills, MCP, command-line tools or URLs yet'**
  String get chatToolsNone;

  /// Skills & Tools: error when the computer doesn’t support the page.
  ///
  /// In en, this message translates to:
  /// **'Posse on the Mac is too old. Update it to see the session’s skills and tools on your phone.'**
  String get chatToolsOldPosse;

  /// Skills & Tools: button in the sheet showing a full URL.
  ///
  /// In en, this message translates to:
  /// **'Open in Browser'**
  String get chatToolsOpenInBrowser;

  /// Skills & Tools: kind shown under a web search in the timeline. {via} is the tool that searched, or “Sent by you”.
  ///
  /// In en, this message translates to:
  /// **'Search · {via}'**
  String chatToolsSearchVia(String via);

  /// Skills & Tools: kind shown under an MCP call that failed. {server} is the MCP server name.
  ///
  /// In en, this message translates to:
  /// **'{server} · Failed'**
  String chatToolsServerFailed(String server);

  /// Skills & Tools: kind shown under a skill call in the timeline.
  ///
  /// In en, this message translates to:
  /// **'Skill'**
  String get chatToolsSkill;

  /// Skills & Tools: filter option showing only skills and MCP servers.
  ///
  /// In en, this message translates to:
  /// **'Skills & MCP'**
  String get chatToolsSkillsMcp;

  /// Skills & Tools: section header of the list of calls, newest first.
  ///
  /// In en, this message translates to:
  /// **'Timeline'**
  String get chatToolsTimeline;

  /// Skills & Tools: page title, opened from the session’s “…” menu.
  ///
  /// In en, this message translates to:
  /// **'Skills & Tools'**
  String get chatToolsTitle;

  /// Skills & Tools: source of a URL the user sent in a message (otherwise the tool or program name is shown).
  ///
  /// In en, this message translates to:
  /// **'Sent by you'**
  String get chatToolsViaUser;

  /// Skills & Tools: filter option and section header for visited websites.
  ///
  /// In en, this message translates to:
  /// **'URLs'**
  String get chatToolsWeb;

  /// Skills & Tools: section header for websites when the agent also ran web searches; two spaces separate the parts.
  ///
  /// In en, this message translates to:
  /// **'URLs  {count, plural, one {{count} search} other {{count} searches}}'**
  String chatToolsWebSearches(int count);

  /// Chat: last row of the conversation while the agent runs a tool. {tool} is the tool name.
  ///
  /// In en, this message translates to:
  /// **'Using {tool}…'**
  String chatUsingTool(String tool);

  /// Chat: last row of the conversation while the agent works and no status line is known.
  ///
  /// In en, this message translates to:
  /// **'Working…'**
  String get chatWorking;

  /// Filter option that shows everything.
  ///
  /// In en, this message translates to:
  /// **'All'**
  String get commonAll;

  /// Button: cancel a dialog.
  ///
  /// In en, this message translates to:
  /// **'Cancel'**
  String get commonCancel;

  /// Button or tooltip: close.
  ///
  /// In en, this message translates to:
  /// **'Close'**
  String get commonClose;

  /// Brief feedback after text is copied.
  ///
  /// In en, this message translates to:
  /// **'Copied'**
  String get commonCopied;

  /// Button: copy the selection.
  ///
  /// In en, this message translates to:
  /// **'Copy'**
  String get commonCopy;

  /// Button: delete.
  ///
  /// In en, this message translates to:
  /// **'Delete'**
  String get commonDelete;

  /// Accessibility label of a loading spinner.
  ///
  /// In en, this message translates to:
  /// **'Loading'**
  String get commonLoading;

  /// Tooltip of the “more” (…) button in a top bar.
  ///
  /// In en, this message translates to:
  /// **'More'**
  String get commonMore;

  /// Button: paste the clipboard.
  ///
  /// In en, this message translates to:
  /// **'Paste'**
  String get commonPaste;

  /// Common: refresh button or tooltip.
  ///
  /// In en, this message translates to:
  /// **'Refresh'**
  String get commonRefresh;

  /// Common: button that restores the default value.
  ///
  /// In en, this message translates to:
  /// **'Reset to Default'**
  String get commonResetToDefault;

  /// Common: button that tries again.
  ///
  /// In en, this message translates to:
  /// **'Retry'**
  String get commonRetry;

  /// Button: save.
  ///
  /// In en, this message translates to:
  /// **'Save'**
  String get commonSave;

  /// Button: select all.
  ///
  /// In en, this message translates to:
  /// **'Select All'**
  String get commonSelectAll;

  /// Remote Desktop › connection settings sheet: error.
  ///
  /// In en, this message translates to:
  /// **'Enter an address first'**
  String get deskAddressRequired;

  /// Remote Desktop: short note over the picture.
  ///
  /// In en, this message translates to:
  /// **'The Mac is already unlocked. The password wasn’t sent.'**
  String get deskAlreadyUnlocked;

  /// Remote Desktop: floating bar button tooltip that leaves the page.
  ///
  /// In en, this message translates to:
  /// **'Back'**
  String get deskBack;

  /// Remote Desktop: banner when capturing the Mac screen failed.
  ///
  /// In en, this message translates to:
  /// **'Capture failed'**
  String get deskCaptureFailed;

  /// Remote Desktop: lock-screen pill key button tooltip.
  ///
  /// In en, this message translates to:
  /// **'Change or Forget Password'**
  String get deskChangePasswordTip;

  /// Remote Desktop: banner while connecting.
  ///
  /// In en, this message translates to:
  /// **'Connecting…'**
  String get deskConnecting;

  /// Remote Desktop: status button tooltip for opening or closing connection details.
  ///
  /// In en, this message translates to:
  /// **'Connection Details'**
  String get deskConnectionDetails;

  /// Remote Desktop › connection settings sheet: title.
  ///
  /// In en, this message translates to:
  /// **'Connection Settings'**
  String get deskConnectionSettings;

  /// Remote Desktop › debug panel: control RPC round-trip latency in milliseconds.
  ///
  /// In en, this message translates to:
  /// **'Control latency {ms} ms'**
  String deskDebugControlLatency(int ms);

  /// Remote Desktop › debug panel: decode time.
  ///
  /// In en, this message translates to:
  /// **'Decode {ms} ms'**
  String deskDebugDecode(String ms);

  /// Remote Desktop › debug panel: first line; fps is the shown frame rate label.
  ///
  /// In en, this message translates to:
  /// **'{fps}  received {received} fps'**
  String deskDebugHeadline(String fps, String received);

  /// Remote Desktop › debug panel: input sequence numbers.
  ///
  /// In en, this message translates to:
  /// **'Input: sent {sent}, acked {acked}'**
  String deskDebugInput(String sent, String acked);

  /// Remote Desktop › debug panel: keyframe recoveries.
  ///
  /// In en, this message translates to:
  /// **'Keyframes {count}'**
  String deskDebugKeyframes(String count);

  /// Remote Desktop › debug panel: lost packets.
  ///
  /// In en, this message translates to:
  /// **'Loss {loss}'**
  String deskDebugLoss(String loss);

  /// Remote Desktop › debug panel: network path.
  ///
  /// In en, this message translates to:
  /// **'Path {path}'**
  String deskDebugPath(String path);

  /// Remote Desktop › debug panel: bitrate line.
  ///
  /// In en, this message translates to:
  /// **'Bitrate {bitrate} ({bytes})  peak {peak}'**
  String deskDebugRate(String bitrate, String bytes, String peak);

  /// Remote Desktop › debug panel: Mac privacy screen is off.
  ///
  /// In en, this message translates to:
  /// **'Privacy screen: Off'**
  String get deskDebugShieldOff;

  /// Remote Desktop › debug panel: Mac privacy screen is active.
  ///
  /// In en, this message translates to:
  /// **'Privacy screen: On'**
  String get deskDebugShieldOn;

  /// Remote Desktop › debug panel: UDP video stream round-trip latency in milliseconds.
  ///
  /// In en, this message translates to:
  /// **'Stream latency {ms} ms'**
  String deskDebugStreamLatency(int ms);

  /// Remote Desktop › debug panel: viewport.
  ///
  /// In en, this message translates to:
  /// **'Zoom {zoom}  pan {x}, {y}'**
  String deskDebugView(String zoom, String x, String y);

  /// Remote Desktop: banner after the viewing session stopped.
  ///
  /// In en, this message translates to:
  /// **'Disconnected'**
  String get deskDisconnected;

  /// Remote Desktop › screen picker: name of another display, numbered left to right.
  ///
  /// In en, this message translates to:
  /// **'Display {number}'**
  String deskDisplayNumbered(String number);

  /// Remote Desktop: banner when viewing ended for any other reason.
  ///
  /// In en, this message translates to:
  /// **'Connection ended'**
  String get deskEndGeneric;

  /// Remote Desktop: banner when the Mac ended the stream because the phone’s receive reports stopped arriving.
  ///
  /// In en, this message translates to:
  /// **'The computer received no reports from the phone'**
  String get deskEndNoReport;

  /// Remote Desktop: banner when viewing was stopped from the Mac.
  ///
  /// In en, this message translates to:
  /// **'Stopped on the Mac'**
  String get deskEndStopped;

  /// Remote Desktop: banner when another Mac or device took over the desktop session.
  ///
  /// In en, this message translates to:
  /// **'Taken over by another device'**
  String get deskEndTakenOver;

  /// Remote Desktop: banner when this phone stopped viewing.
  ///
  /// In en, this message translates to:
  /// **'Stopped viewing'**
  String get deskEndUnsubscribed;

  /// Remote Desktop: lock-screen pill button when no password is saved.
  ///
  /// In en, this message translates to:
  /// **'Enter Password'**
  String get deskEnterPassword;

  /// Remote Desktop › screen picker: section title for whole displays.
  ///
  /// In en, this message translates to:
  /// **'Entire Screen'**
  String get deskEntireScreen;

  /// Remote Desktop › debug panel: input log line; point is “x, y”.
  ///
  /// In en, this message translates to:
  /// **'Click {point}'**
  String deskEventClick(String point);

  /// Remote Desktop › debug panel: input log line for a multi-click; point is “x, y”.
  ///
  /// In en, this message translates to:
  /// **'{count, plural, one {{count} click} other {{count} clicks}} {point}'**
  String deskEventClicks(int count, String point);

  /// Remote Desktop › debug panel: input log line when a drag presses.
  ///
  /// In en, this message translates to:
  /// **'Down {point}'**
  String deskEventDown(String point);

  /// Remote Desktop › debug panel: input log line while dragging.
  ///
  /// In en, this message translates to:
  /// **'Drag {point}'**
  String deskEventMove(String point);

  /// Remote Desktop › debug panel: input log line when the pointer moves.
  ///
  /// In en, this message translates to:
  /// **'Point {point}'**
  String deskEventPoint(String point);

  /// Remote Desktop › debug panel: input log line.
  ///
  /// In en, this message translates to:
  /// **'Right-click {point}'**
  String deskEventRightClick(String point);

  /// Remote Desktop › debug panel: input log line.
  ///
  /// In en, this message translates to:
  /// **'Scroll {dx}, {dy}'**
  String deskEventScroll(String dx, String dy);

  /// Remote Desktop › debug panel: input log line for an inertia scroll.
  ///
  /// In en, this message translates to:
  /// **'Scroll {dx}, {dy} inertia'**
  String deskEventScrollInertia(String dx, String dy);

  /// Remote Desktop › debug panel: input log line for typed text.
  ///
  /// In en, this message translates to:
  /// **'Text {text}'**
  String deskEventText(String text);

  /// Remote Desktop › debug panel: input log line when a drag releases.
  ///
  /// In en, this message translates to:
  /// **'Up {point}'**
  String deskEventUp(String point);

  /// Remote Desktop: banner when another phone is already watching this Mac.
  ///
  /// In en, this message translates to:
  /// **'Another phone is viewing'**
  String get deskFailBusy;

  /// Remote Desktop: banner when the Mac and the phone share no video codec.
  ///
  /// In en, this message translates to:
  /// **'This computer can’t encode video this phone can play'**
  String get deskFailCodec;

  /// Remote Desktop: banner when the connection to the computer dropped.
  ///
  /// In en, this message translates to:
  /// **'Connection lost'**
  String get deskFailDisconnected;

  /// Remote Desktop: banner for any other connection failure.
  ///
  /// In en, this message translates to:
  /// **'Couldn’t connect'**
  String get deskFailGeneric;

  /// Remote Desktop: banner when connected to a Linux or headless host that does not support screen capture.
  ///
  /// In en, this message translates to:
  /// **'Remote desktop is not available on this host'**
  String get deskFailHostUnsupported;

  /// Remote Desktop: banner when the guessed LAN address doesn’t reach the Mac.
  ///
  /// In en, this message translates to:
  /// **'This phone and the Mac aren’t on the same local network'**
  String get deskFailLan;

  /// Remote Desktop: banner when this device has no desktop viewer support.
  ///
  /// In en, this message translates to:
  /// **'This device can’t view the desktop'**
  String get deskFailNoPlugin;

  /// Remote Desktop: banner when the computer’s Posse is too old to stream the desktop.
  ///
  /// In en, this message translates to:
  /// **'Posse on this computer needs an update'**
  String get deskFailOutdated;

  /// Remote Desktop: banner when neither the direct path nor the relay delivers the picture.
  ///
  /// In en, this message translates to:
  /// **'Neither a direct connection nor the relay works'**
  String get deskFailRoute;

  /// Remote Desktop: banner when Posse lacks the screen recording permission on the Mac.
  ///
  /// In en, this message translates to:
  /// **'Allow screen recording on the Mac'**
  String get deskFailScreenPermission;

  /// Remote Desktop › picture menu: show the entire selected desktop or window on the phone again after zooming.
  ///
  /// In en, this message translates to:
  /// **'Fit to Screen'**
  String get deskFitScreen;

  /// Remote Desktop › unlock sheet: button.
  ///
  /// In en, this message translates to:
  /// **'Forget Password'**
  String get deskForgetPassword;

  /// Remote Desktop: connection details label in place of the frame rate when the picture isn’t changing.
  ///
  /// In en, this message translates to:
  /// **'Still'**
  String get deskFpsStill;

  /// Remote Desktop > screen picker: transmitted picture resolution, independent of frame rate.
  ///
  /// In en, this message translates to:
  /// **'Resolution'**
  String get deskQuality;

  /// Remote Desktop > Resolution: adapt picture size to the phone and network.
  ///
  /// In en, this message translates to:
  /// **'Auto'**
  String get deskQualityAuto;

  /// Remote Desktop › screen picker: section title for choosing the Mac's capture frame rate cap (Auto, 60, 30, 15).
  ///
  /// In en, this message translates to:
  /// **'Frame Rate'**
  String get deskFrameRate;

  /// Remote Desktop › screen picker › Frame Rate: segment that lets the Mac pick the frame rate from the network bitrate.
  ///
  /// In en, this message translates to:
  /// **'Auto'**
  String get deskFrameRateAuto;

  /// Remote Desktop › gesture help: action name.
  ///
  /// In en, this message translates to:
  /// **'Click'**
  String get deskGestureClick;

  /// Remote Desktop › gesture help: note at the bottom.
  ///
  /// In en, this message translates to:
  /// **'Tap anywhere to close'**
  String get deskGestureDismiss;

  /// Remote Desktop › gesture help: action name.
  ///
  /// In en, this message translates to:
  /// **'Drag'**
  String get deskGestureDrag;

  /// Remote Desktop › gesture help: how to drag in direct touch mode.
  ///
  /// In en, this message translates to:
  /// **'Long-press until it buzzes, then drag'**
  String get deskGestureLongPressDrag;

  /// Remote Desktop › gesture help: action name.
  ///
  /// In en, this message translates to:
  /// **'Move Pointer'**
  String get deskGestureMovePointer;

  /// Remote Desktop › gesture help: action name for moving the zoomed-in picture.
  ///
  /// In en, this message translates to:
  /// **'Pan'**
  String get deskGesturePan;

  /// Remote Desktop › gesture help: how to zoom.
  ///
  /// In en, this message translates to:
  /// **'Pinch'**
  String get deskGesturePinch;

  /// Remote Desktop › gesture help: action name.
  ///
  /// In en, this message translates to:
  /// **'Right-Click'**
  String get deskGestureRightClick;

  /// Remote Desktop › gesture help: action name.
  ///
  /// In en, this message translates to:
  /// **'Scroll'**
  String get deskGestureScroll;

  /// Remote Desktop › gesture help: how to move the pointer in trackpad mode.
  ///
  /// In en, this message translates to:
  /// **'Slide one finger'**
  String get deskGestureSlideOne;

  /// Remote Desktop › gesture help: how to click in direct touch mode.
  ///
  /// In en, this message translates to:
  /// **'Tap one finger'**
  String get deskGestureTap;

  /// Remote Desktop › gesture help: how to click in trackpad mode.
  ///
  /// In en, this message translates to:
  /// **'Tap one finger; clicks at the pointer'**
  String get deskGestureTapAtPointer;

  /// Remote Desktop › gesture help: how to drag in trackpad mode.
  ///
  /// In en, this message translates to:
  /// **'Slide three fingers'**
  String get deskGestureThreeFingerDrag;

  /// Remote Desktop › gesture help: button to switch to direct touch mode.
  ///
  /// In en, this message translates to:
  /// **'Try Direct'**
  String get deskGestureSwitchDirect;

  /// Remote Desktop › gesture help: button to switch to trackpad mode.
  ///
  /// In en, this message translates to:
  /// **'Try Trackpad'**
  String get deskGestureSwitchTrackpad;

  /// Remote Desktop: title of the gesture help and tooltip of its button in the floating bar.
  ///
  /// In en, this message translates to:
  /// **'Gestures'**
  String get deskGestureTitle;

  /// Remote Desktop › gesture help: prompt in the interactive practice box for direct touch mode.
  ///
  /// In en, this message translates to:
  /// **'Tap the target to try'**
  String get deskGestureTryDirect;

  /// Remote Desktop › gesture help: completion state in the interactive practice box.
  ///
  /// In en, this message translates to:
  /// **'Got it!'**
  String get deskGestureTryDone;

  /// Remote Desktop › gesture help: prompt in the interactive practice box for trackpad mode.
  ///
  /// In en, this message translates to:
  /// **'Slide pointer to target, then tap'**
  String get deskGestureTryTrackpad;

  /// Remote Desktop › gesture help: how to scroll.
  ///
  /// In en, this message translates to:
  /// **'Drag two fingers'**
  String get deskGestureTwoFingerDrag;

  /// Remote Desktop › gesture help: how to right-click.
  ///
  /// In en, this message translates to:
  /// **'Tap two fingers'**
  String get deskGestureTwoFingerTap;

  /// Remote Desktop › gesture help: action name.
  ///
  /// In en, this message translates to:
  /// **'Zoom'**
  String get deskGestureZoom;

  /// Remote Desktop › gesture help: how to pan in direct touch mode.
  ///
  /// In en, this message translates to:
  /// **'Drag one finger when zoomed in'**
  String get deskGestureZoomedDrag;

  /// Remote Desktop › connection settings sheet: field label.
  ///
  /// In en, this message translates to:
  /// **'Host'**
  String get deskHost;

  /// Remote Desktop: banner when the phone reached the Mac through a tunnel the video can’t use.
  ///
  /// In en, this message translates to:
  /// **'The picture can’t get through the tunnel. On the same Wi-Fi, scan this Mac’s LAN code, or use Tailscale.'**
  String get deskIndirect;

  /// Remote Desktop: floating bar button tooltip.
  ///
  /// In en, this message translates to:
  /// **'Keyboard'**
  String get deskKeyboard;

  /// Remote Desktop › laptop deck: tooltip for the backspace key.
  ///
  /// In en, this message translates to:
  /// **'Delete'**
  String get deskLaptopBackspace;

  /// Remote Desktop › laptop deck: tooltip for the Caps Lock key.
  ///
  /// In en, this message translates to:
  /// **'Caps Lock'**
  String get deskLaptopCapsLock;

  /// Remote Desktop › laptop deck: tooltip for the forward delete key.
  ///
  /// In en, this message translates to:
  /// **'Forward Delete'**
  String get deskLaptopForwardDelete;

  /// Remote Desktop › laptop deck: button tooltip to collapse the built-in keyboard into a large trackpad.
  ///
  /// In en, this message translates to:
  /// **'Large Trackpad'**
  String get deskLaptopPadOnly;

  /// Remote Desktop › laptop deck: tooltip for the Return key.
  ///
  /// In en, this message translates to:
  /// **'Return'**
  String get deskLaptopReturn;

  /// Remote Desktop › laptop deck: button tooltip to restore the built-in compact keyboard.
  ///
  /// In en, this message translates to:
  /// **'Built-in Keyboard'**
  String get deskLaptopShowKeyboard;

  /// Remote Desktop › laptop deck: label on the Space bar.
  ///
  /// In en, this message translates to:
  /// **'Space'**
  String get deskLaptopSpace;

  /// Remote Desktop › laptop deck: button tooltip to toggle the system IME keyboard.
  ///
  /// In en, this message translates to:
  /// **'System Keyboard'**
  String get deskLaptopSystemKeyboard;

  /// Remote Desktop › laptop deck: subtle watermark label on the dedicated trackpad area.
  ///
  /// In en, this message translates to:
  /// **'Trackpad'**
  String get deskLaptopTrackpad;

  /// Remote Desktop › screen picker: loading note.
  ///
  /// In en, this message translates to:
  /// **'Listing windows…'**
  String get deskListingWindows;

  /// Remote Desktop: banner and lock-screen pill label when the Mac is locked.
  ///
  /// In en, this message translates to:
  /// **'Mac is locked'**
  String get deskMacLocked;

  /// Remote Desktop › screen picker: name of the main display when macOS gives none.
  ///
  /// In en, this message translates to:
  /// **'Main Display'**
  String get deskMainDisplay;

  /// Remote Desktop › shortcut bar: key that opens Mission Control.
  ///
  /// In en, this message translates to:
  /// **'Mission Control'**
  String get deskMissionControl;

  /// Remote Desktop › gesture help: badge naming the direct touch input mode.
  ///
  /// In en, this message translates to:
  /// **'Direct Touch Mode'**
  String get deskModeDirect;

  /// Remote Desktop › gesture help: badge naming the trackpad input mode.
  ///
  /// In en, this message translates to:
  /// **'Trackpad Mode'**
  String get deskModeTrackpad;

  /// Remote Desktop: note over the picture when Posse lacks the Accessibility permission on the Mac.
  ///
  /// In en, this message translates to:
  /// **'View only. Turn on Accessibility for Posse on the Mac to control it.'**
  String get deskNoAccessibility;

  /// Remote Desktop: fallback retry button after consecutive failures when manual quality or address overrides are active.
  ///
  /// In en, this message translates to:
  /// **'Reset to Auto & Retry'**
  String get deskFallbackAutoRetry;

  /// Remote Desktop: top pill label while observe-only mode is active.
  ///
  /// In en, this message translates to:
  /// **'Observing'**
  String get deskObserveBadge;

  /// Remote Desktop: button on the observing pill to resume controlling the Mac.
  ///
  /// In en, this message translates to:
  /// **'Control'**
  String get deskObserveExit;

  /// Remote Desktop › settings sheet: description of observe-only mode.
  ///
  /// In en, this message translates to:
  /// **'View only without controlling the Mac.'**
  String get deskObserveNote;

  /// Remote Desktop › settings sheet: toggle title for observe-only mode.
  ///
  /// In en, this message translates to:
  /// **'Observe Mode'**
  String get deskObserveTitle;

  /// Remote Desktop: banner and connection settings note when no computer is connected.
  ///
  /// In en, this message translates to:
  /// **'No computer connected'**
  String get deskNoComputer;

  /// Remote Desktop: short note over the picture.
  ///
  /// In en, this message translates to:
  /// **'Saved password forgotten'**
  String get deskPasswordForgotten;

  /// Remote Desktop › unlock sheet: password field placeholder.
  ///
  /// In en, this message translates to:
  /// **'Login Password'**
  String get deskPasswordHint;

  /// Remote Desktop: short note over the picture.
  ///
  /// In en, this message translates to:
  /// **'Couldn’t save the password'**
  String get deskPasswordSaveFailed;

  /// Remote Desktop: short note over the picture.
  ///
  /// In en, this message translates to:
  /// **'Password saved'**
  String get deskPasswordSaved;

  /// Remote Desktop › debug panel: the picture comes over the local network.
  ///
  /// In en, this message translates to:
  /// **'Direct'**
  String get deskPathLan;

  /// Remote Desktop › debug panel: the picture comes over a hole-punched direct UDP path.
  ///
  /// In en, this message translates to:
  /// **'Direct (Hole-Punched)'**
  String get deskPathPunched;

  /// Remote Desktop › debug panel: the picture comes through the relay.
  ///
  /// In en, this message translates to:
  /// **'Relay'**
  String get deskPathRelay;

  /// Remote Desktop › debug panel: the picture comes over Tailscale.
  ///
  /// In en, this message translates to:
  /// **'Tailscale'**
  String get deskPathTailscale;

  /// Remote Desktop › debug panel: the picture comes over built-in Tailscale DERP relay.
  ///
  /// In en, this message translates to:
  /// **'Tailscale Relay (DERP)'**
  String get deskPathTailscaleDerp;

  /// Remote Desktop › debug panel: the picture comes directly over built-in Tailscale.
  ///
  /// In en, this message translates to:
  /// **'Tailscale Direct'**
  String get deskPathTailscaleDirect;

  /// Remote Desktop: banner while the app is in the background.
  ///
  /// In en, this message translates to:
  /// **'Paused (in background)'**
  String get deskPaused;

  /// Remote Desktop › connection settings sheet: field label.
  ///
  /// In en, this message translates to:
  /// **'Port'**
  String get deskPort;

  /// Remote Desktop › connection settings sheet: error.
  ///
  /// In en, this message translates to:
  /// **'Port must be from 1 to 65535'**
  String get deskPortRange;

  /// Remote Desktop: banner button after the Mac stopped this viewing session.
  ///
  /// In en, this message translates to:
  /// **'Reconnect'**
  String get deskReconnect;

  /// Remote Desktop: short status while reconnecting to the Mac.
  ///
  /// In en, this message translates to:
  /// **'Reconnecting…'**
  String get deskReconnecting;

  /// Remote Desktop › unlock sheet: checkbox chip.
  ///
  /// In en, this message translates to:
  /// **'Remember'**
  String get deskRemember;

  /// Remote Desktop › screen picker: resolution of the main display.
  ///
  /// In en, this message translates to:
  /// **'{width} × {height} · Main'**
  String deskResolutionMain(String width, String height);

  /// Remote Desktop: hint under the screen recording permission banner.
  ///
  /// In en, this message translates to:
  /// **'On the Mac, turn on Posse in System Settings › Privacy & Security › Screen & System Audio Recording, then retry.'**
  String get deskScreenPermissionHint;

  /// Remote Desktop › top-right status pill: compact badge shown while the Mac privacy screen is active.
  ///
  /// In en, this message translates to:
  /// **'Shield'**
  String get deskShieldBadge;

  /// Remote Desktop: short toast after turning off the Mac privacy screen from the status pill.
  ///
  /// In en, this message translates to:
  /// **'Privacy screen off'**
  String get deskShieldDisabledNote;

  /// Remote Desktop: short toast after turning on the Mac privacy screen from the status pill.
  ///
  /// In en, this message translates to:
  /// **'Privacy screen on'**
  String get deskShieldEnabledNote;

  /// Remote Desktop › settings sheet: explanation for the Mac privacy screen switch.
  ///
  /// In en, this message translates to:
  /// **'Keep the Mac display blacked out while viewing and controlling from this device.'**
  String get deskShieldNote;

  /// Remote Desktop › turn off privacy screen confirmation sheet: primary action button.
  ///
  /// In en, this message translates to:
  /// **'Turn Off'**
  String get deskShieldOffConfirmAction;

  /// Remote Desktop › turn off privacy screen confirmation sheet: warning explanation.
  ///
  /// In en, this message translates to:
  /// **'The Mac’s physical display will immediately show your desktop again.'**
  String get deskShieldOffConfirmBody;

  /// Remote Desktop › turn off privacy screen confirmation sheet: title.
  ///
  /// In en, this message translates to:
  /// **'Turn off Privacy Screen?'**
  String get deskShieldOffConfirmTitle;

  /// Remote Desktop: error message shown when enabling the Mac privacy screen before a local unlock password is set.
  ///
  /// In en, this message translates to:
  /// **'Set a screen saver password on your Mac first.'**
  String get deskShieldPasswordRequired;

  /// Remote Desktop › settings sheet: toggle label for the Mac privacy screen.
  ///
  /// In en, this message translates to:
  /// **'Privacy Screen'**
  String get deskShieldTitle;

  /// Remote Desktop: floating bar button tooltip that shows the shortcut key bar.
  ///
  /// In en, this message translates to:
  /// **'Shortcuts'**
  String get deskShortcuts;

  /// Remote Desktop › shortcut bar: compact label for App Windows (Control+Down).
  ///
  /// In en, this message translates to:
  /// **'⌃↓'**
  String get deskShortcutAppWindows;

  /// Remote Desktop › shortcut bar: tooltip for App Windows.
  ///
  /// In en, this message translates to:
  /// **'App Windows (⌃↓)'**
  String get deskShortcutAppWindowsTip;

  /// Remote Desktop › shortcut bar: compact label for Spotlight (Command+Space).
  ///
  /// In en, this message translates to:
  /// **'⌘␣'**
  String get deskShortcutSpotlight;

  /// Remote Desktop › shortcut bar: tooltip for Spotlight.
  ///
  /// In en, this message translates to:
  /// **'Spotlight (⌘Space)'**
  String get deskShortcutSpotlightTip;

  /// Remote Desktop › shortcut bar: compact label for Switch App (Command+Tab).
  ///
  /// In en, this message translates to:
  /// **'⌘⇥'**
  String get deskShortcutSwitchApp;

  /// Remote Desktop › shortcut bar: tooltip for Switch App.
  ///
  /// In en, this message translates to:
  /// **'Switch App (⌘Tab)'**
  String get deskShortcutSwitchAppTip;

  /// Remote Desktop › shortcut bar: compact label for switching Mac input source (Control+Space).
  ///
  /// In en, this message translates to:
  /// **'⌃␣'**
  String get deskShortcutSwitchInput;

  /// Remote Desktop › shortcut bar: tooltip for switching Mac input source.
  ///
  /// In en, this message translates to:
  /// **'Switch Input Source (⌃Space)'**
  String get deskShortcutSwitchInputTip;

  /// Remote Desktop › shortcut bar: key that moves one space left.
  ///
  /// In en, this message translates to:
  /// **'◀ Space'**
  String get deskSpaceLeft;

  /// Remote Desktop › shortcut bar: key that moves one space right.
  ///
  /// In en, this message translates to:
  /// **'Space ▶'**
  String get deskSpaceRight;

  /// Remote Desktop: step 2 in initial connection progress.
  ///
  /// In en, this message translates to:
  /// **'Channel'**
  String get deskStepChannel;

  /// Remote Desktop: step 1 in initial connection progress.
  ///
  /// In en, this message translates to:
  /// **'Connect'**
  String get deskStepConnect;

  /// Remote Desktop: step 3 in initial connection progress.
  ///
  /// In en, this message translates to:
  /// **'Picture'**
  String get deskStepPicture;

  /// Remote Desktop: floating bar button tooltip.
  ///
  /// In en, this message translates to:
  /// **'Switch to Landscape'**
  String get deskToLandscape;

  /// Remote Desktop: floating bar button tooltip.
  ///
  /// In en, this message translates to:
  /// **'Switch to Portrait'**
  String get deskToPortrait;

  /// Remote Desktop: floating toolbar button tooltip when expanded.
  ///
  /// In en, this message translates to:
  /// **'Collapse Toolbar'**
  String get deskToolbarCollapse;

  /// Remote Desktop: floating toolbar button tooltip when collapsed.
  ///
  /// In en, this message translates to:
  /// **'Expand Toolbar'**
  String get deskToolbarExpand;

  /// Remote Desktop: brief hint shown immediately after hiding floating controls.
  ///
  /// In en, this message translates to:
  /// **'Controls hidden. Tap the right-edge button or 3-finger tap to restore.'**
  String get deskToolbarHiddenHint;

  /// Remote Desktop › settings: action title to hide floating controls.
  ///
  /// In en, this message translates to:
  /// **'Hide Floating Controls'**
  String get deskToolbarHide;

  /// Remote Desktop › settings: subtitle explaining how to restore hidden floating controls.
  ///
  /// In en, this message translates to:
  /// **'Keeps an edge button to restore'**
  String get deskToolbarHideNote;

  /// Remote Desktop: tooltip for the edge button that restores hidden controls.
  ///
  /// In en, this message translates to:
  /// **'Show Controls'**
  String get deskToolbarRestore;

  /// Remote Desktop: button label inside the hidden-controls toast to restore controls immediately.
  ///
  /// In en, this message translates to:
  /// **'Restore'**
  String get deskToolbarRestoreAction;

  /// Remote Desktop › debug panel: button that opens connection settings.
  ///
  /// In en, this message translates to:
  /// **'UDP Address'**
  String get deskUdpAddress;

  /// Remote Desktop: button that unlocks the Mac (lock-screen pill and unlock sheet).
  ///
  /// In en, this message translates to:
  /// **'Unlock'**
  String get deskUnlock;

  /// Remote Desktop: the unlock button on the lock-screen pill for a few seconds after the password was sent; it can't be tapped again meanwhile.
  ///
  /// In en, this message translates to:
  /// **'Unlocking…'**
  String get deskUnlocking;

  /// Remote Desktop › unlock sheet: explanation when the password can be remembered.
  ///
  /// In en, this message translates to:
  /// **'“Remember” stores the password on this phone only.'**
  String get deskUnlockNoteRemember;

  /// Remote Desktop › connection settings sheet: button that applies the address.
  ///
  /// In en, this message translates to:
  /// **'Use'**
  String get deskUse;

  /// Remote Desktop: floating bar button tooltip that opens the screen and window picker.
  ///
  /// In en, this message translates to:
  /// **'Choose Screen or Window'**
  String get deskViewTip;

  /// Remote Desktop: banner while waiting for the first frame.
  ///
  /// In en, this message translates to:
  /// **'Connected. Waiting for the picture…'**
  String get deskWaitingPicture;

  /// Remote Desktop: short note over the picture when the watched window disappears.
  ///
  /// In en, this message translates to:
  /// **'The window closed or left this space. Showing the entire screen.'**
  String get deskWindowGone;

  /// Remote Desktop › screen picker: section title for single windows.
  ///
  /// In en, this message translates to:
  /// **'Windows'**
  String get deskWindows;

  /// Remote Desktop › screen picker: empty note.
  ///
  /// In en, this message translates to:
  /// **'No windows in this space can be viewed on their own'**
  String get deskWindowsEmpty;

  /// Remote Desktop › screen picker: error note.
  ///
  /// In en, this message translates to:
  /// **'Couldn’t list windows. Try again later.'**
  String get deskWindowsError;

  /// Error when a pairing code can’t be parsed.
  ///
  /// In en, this message translates to:
  /// **'The pairing code isn’t valid. Scan it again or copy it again.'**
  String get errorBadPairingCode;

  /// Error from an older Mac when opening a binary file.
  ///
  /// In en, this message translates to:
  /// **'This is a binary file and can’t be opened as text.'**
  String get errorBinaryFile;

  /// Error when the socket to the Mac can’t be opened.
  ///
  /// In en, this message translates to:
  /// **'Can’t connect to the Mac. Make sure Posse is open on the Mac and both are on the same network.'**
  String get errorCantConnect;

  /// Error when the connection to the Mac drops; the app reconnects by itself.
  ///
  /// In en, this message translates to:
  /// **'Lost the connection to the Mac. Reconnecting…'**
  String get errorConnectionLost;

  /// Error from an older Mac when a file is too large.
  ///
  /// In en, this message translates to:
  /// **'The file is too large to open on the phone.'**
  String get errorFileTooLarge;

  /// Error when the first connection after pairing keeps failing (Mac off, or network permission not granted).
  ///
  /// In en, this message translates to:
  /// **'Can’t connect to the Mac. Make sure Posse is open on the Mac and both are on the same network, and allow Posse to use wireless data and the local network in the phone’s Settings.'**
  String get errorFirstConnect;

  /// Error when creating a session and the Mac’s reply has no terminal.
  ///
  /// In en, this message translates to:
  /// **'The Mac didn’t return the new terminal'**
  String get errorNoNewTerminal;

  /// Error from an older Mac when the path isn’t a file.
  ///
  /// In en, this message translates to:
  /// **'This isn’t a file.'**
  String get errorNotAFile;

  /// Error when an action needs the Mac but the phone isn’t connected.
  ///
  /// In en, this message translates to:
  /// **'Not connected to the Mac yet'**
  String get errorNotConnected;

  /// Error when the Mac’s Posse rejects the phone’s handshake because it is an older version.
  ///
  /// In en, this message translates to:
  /// **'Posse on the Mac is too old to connect to this app. Update Posse on the Mac.'**
  String get errorDesktopTooOld;

  /// Error when the Mac’s Posse doesn’t know a request.
  ///
  /// In en, this message translates to:
  /// **'Posse on the Mac is too old for this. Update Posse on the Mac.'**
  String get errorOldDesktop;

  /// Error from an older Mac when a path is outside the workspace.
  ///
  /// In en, this message translates to:
  /// **'The path isn’t in the workspace.'**
  String get errorOutsideWorkspace;

  /// Error shown when a request to the Mac times out.
  ///
  /// In en, this message translates to:
  /// **'The Mac isn’t responding. It may be asleep, or the network is down.'**
  String get errorTimeout;

  /// File viewer: shown instead of the content of a binary file.
  ///
  /// In en, this message translates to:
  /// **'Binary file; its content can’t be shown on the phone'**
  String get filesBinary;

  /// Markdown preview: brief notice when a link can’t be opened. {url} is the link.
  ///
  /// In en, this message translates to:
  /// **'Couldn’t open this link: {url}'**
  String filesCantOpenLink(String url);

  /// Chat and Terminal: tooltip of the top-bar button that opens Git changes and the file tree.
  ///
  /// In en, this message translates to:
  /// **'Changes and Files'**
  String get filesChangesAndFiles;

  /// Markdown preview: title of a collapsible <details> section that has no <summary>.
  ///
  /// In en, this message translates to:
  /// **'Details'**
  String get filesDetails;

  /// Download dialog and video player: error when the connection dropped mid-download.
  ///
  /// In en, this message translates to:
  /// **'Lost the connection to the Mac. The downloaded part is kept.'**
  String get filesDownloadDisconnected;

  /// Download dialog: error when the computer doesn’t support downloads.
  ///
  /// In en, this message translates to:
  /// **'Posse on the Mac is too old. Update it to download files.'**
  String get filesDownloadOldPosse;

  /// Download dialog: error when the download timed out.
  ///
  /// In en, this message translates to:
  /// **'The network is too slow and the download didn’t finish. The downloaded part is kept.'**
  String get filesDownloadSlow;

  /// Files: empty state of a folder.
  ///
  /// In en, this message translates to:
  /// **'This folder is empty'**
  String get filesEmptyFolder;

  /// Download dialog: progress text before the size is known.
  ///
  /// In en, this message translates to:
  /// **'Getting the file from the Mac…'**
  String get filesFetching;

  /// Video player: progress text before the size is known.
  ///
  /// In en, this message translates to:
  /// **'Getting the video from the Mac…'**
  String get filesFetchingVideo;

  /// Video player: progress text. {done} and {total} are formatted sizes like “12 MB”.
  ///
  /// In en, this message translates to:
  /// **'Getting the video from the Mac  {done} / {total}'**
  String filesFetchingVideoProgress(String done, String total);

  /// Files: placeholder of the inline search field above the file tree.
  ///
  /// In en, this message translates to:
  /// **'Find by name or path'**
  String get filesFindButton;

  /// Save: error when the photo library permission was denied.
  ///
  /// In en, this message translates to:
  /// **'Posse can’t access Photos. Allow access to Photos in Settings.'**
  String get filesNoAlbumAccess;

  /// File viewer: notice above a large file shown without syntax colors.
  ///
  /// In en, this message translates to:
  /// **'Large file; syntax highlighting is off'**
  String get filesNoHighlight;

  /// Save: error when the phone is out of space.
  ///
  /// In en, this message translates to:
  /// **'Not enough space on the phone; nothing was saved to Photos'**
  String get filesNoSpace;

  /// Save (Android): error when the storage permission was denied.
  ///
  /// In en, this message translates to:
  /// **'Posse can’t access storage. Allow storage access in Settings.'**
  String get filesNoStorageAccess;

  /// Markdown preview: brief notice when a relative link points outside the workspace.
  ///
  /// In en, this message translates to:
  /// **'This file isn’t in the current workspace and can’t be opened on the phone'**
  String get filesNotInWorkspace;

  /// Video player: tooltip of the pause button.
  ///
  /// In en, this message translates to:
  /// **'Pause'**
  String get filesPause;

  /// Video player: tooltip of the play button.
  ///
  /// In en, this message translates to:
  /// **'Play'**
  String get filesPlay;

  /// File viewer: button that switches a Markdown file from source to rendered preview.
  ///
  /// In en, this message translates to:
  /// **'Preview'**
  String get filesPreview;

  /// Download dialog and video player: button that continues an interrupted download.
  ///
  /// In en, this message translates to:
  /// **'Resume Download'**
  String get filesResumeDownload;

  /// Save sheet and viewer: action that saves an image or video to the photo library.
  ///
  /// In en, this message translates to:
  /// **'Save to Photos'**
  String get filesSaveToAlbum;

  /// Save: error when saving to the photo library failed for a reason other than permission or space.
  ///
  /// In en, this message translates to:
  /// **'Couldn’t save to Photos. Try again later.'**
  String get filesSaveToAlbumFailed;

  /// Save sheet and viewer (Android): action that saves a file to Downloads/Posse.
  ///
  /// In en, this message translates to:
  /// **'Save to Downloads'**
  String get filesSaveToDownloads;

  /// Save (Android): error when saving to Downloads failed for a reason other than permission.
  ///
  /// In en, this message translates to:
  /// **'Couldn’t save to Downloads. Try again later.'**
  String get filesSaveToDownloadsFailed;

  /// Save: brief notice after saving to the photo library.
  ///
  /// In en, this message translates to:
  /// **'Saved to the “Posse” album in Photos'**
  String get filesSavedToAlbum;

  /// Save (Android): brief notice after saving to Downloads. {name} is the saved file name.
  ///
  /// In en, this message translates to:
  /// **'Saved to Downloads/Posse: {name}'**
  String filesSavedToDownloads(String name);

  /// Save sheet and viewer: action that opens the system share sheet.
  ///
  /// In en, this message translates to:
  /// **'Share'**
  String get filesShare;

  /// File viewer: button that switches a previewable file from preview to source.
  ///
  /// In en, this message translates to:
  /// **'Source'**
  String get filesSource;

  /// File viewer: error shown when an SVG file cannot be rendered in preview mode.
  ///
  /// In en, this message translates to:
  /// **'Cannot render this SVG'**
  String get filesSvgError;

  /// Files: page title; the workspace path is shown below it.
  ///
  /// In en, this message translates to:
  /// **'Files'**
  String get filesTitle;

  /// Download dialog: error for files over 500 MB.
  ///
  /// In en, this message translates to:
  /// **'The file is larger than 500 MB and won’t be downloaded to the phone'**
  String get filesTooLarge;

  /// File viewer: notice above a truncated file.
  ///
  /// In en, this message translates to:
  /// **'The file is too large; showing only the first 512 KB'**
  String get filesTruncated;

  /// Video player: error when the player failed. {error} is the reason.
  ///
  /// In en, this message translates to:
  /// **'This video can’t be played on the phone: {error}'**
  String filesVideoCantPlay(String error);

  /// Video player: error when the computer doesn’t support video download.
  ///
  /// In en, this message translates to:
  /// **'Posse on the Mac is too old. Update it to play videos on your phone.'**
  String get filesVideoOldPosse;

  /// Video player: error when the download timed out.
  ///
  /// In en, this message translates to:
  /// **'The network is too slow and the video didn’t finish downloading. The downloaded part is kept.'**
  String get filesVideoSlow;

  /// Video player: error for videos over 500 MB.
  ///
  /// In en, this message translates to:
  /// **'The video is larger than 500 MB and won’t be downloaded to the phone'**
  String get filesVideoTooLarge;

  /// Git changes: branch card chip, commits not yet pushed.
  ///
  /// In en, this message translates to:
  /// **'{count} ahead'**
  String gitAhead(int count);

  /// Git changes: branch card chip, commits not yet pulled.
  ///
  /// In en, this message translates to:
  /// **'{count} behind'**
  String gitBehind(int count);

  /// Git changes: title of the bottom sheet listing branches to switch to.
  ///
  /// In en, this message translates to:
  /// **'Switch Branch'**
  String get gitBranchesTitle;

  /// Git changes: title of the sheet choosing which repository to switch branches in, when the workspace has several.
  ///
  /// In en, this message translates to:
  /// **'Switch Branch In'**
  String get gitBranchesPickRepo;

  /// Git changes: placeholder of the search box in the branch sheet.
  ///
  /// In en, this message translates to:
  /// **'Search branches'**
  String get gitBranchesSearch;

  /// Git changes: branch sheet section of local branches.
  ///
  /// In en, this message translates to:
  /// **'Local'**
  String get gitBranchesLocal;

  /// Git changes: branch sheet section of remote branches.
  ///
  /// In en, this message translates to:
  /// **'Remote'**
  String get gitBranchesRemote;

  /// Git changes: branch sheet text when the search matches nothing.
  ///
  /// In en, this message translates to:
  /// **'No matching branches'**
  String get gitBranchesNoMatch;

  /// Git changes: branch sheet row subtitle of the checked-out branch.
  ///
  /// In en, this message translates to:
  /// **'Current branch'**
  String get gitBranchCurrent;

  /// Git changes: branch sheet row subtitle when another Posse workspace has the branch checked out; tapping opens that workspace.
  ///
  /// In en, this message translates to:
  /// **'Checked out in {workspace}'**
  String gitBranchInWorkspace(String workspace);

  /// Git changes: branch sheet row subtitle when a worktree outside Posse has the branch checked out; it can't be switched to. dir is the folder name.
  ///
  /// In en, this message translates to:
  /// **'Checked out in worktree {dir}'**
  String gitBranchInWorktree(String dir);

  /// Git changes: branch sheet notice while a merge or rebase is in progress. operation is a git word like rebase.
  ///
  /// In en, this message translates to:
  /// **'Finish the {operation} before switching branches'**
  String gitBranchesBusy(String operation);

  /// Git changes: title of the confirmation before switching branches while an agent is working.
  ///
  /// In en, this message translates to:
  /// **'{agent} Is Working in This Workspace'**
  String gitCheckoutAgentTitle(String agent);

  /// Git changes: body of the confirmation before switching branches while an agent is working.
  ///
  /// In en, this message translates to:
  /// **'Switching branches changes files in the working directory and may disrupt the edits it is making.'**
  String get gitCheckoutAgentBody;

  /// Git changes: confirm button to switch branches while an agent is working.
  ///
  /// In en, this message translates to:
  /// **'Switch Anyway'**
  String get gitCheckoutAnyway;

  /// Git changes: snack bar after switching branches.
  ///
  /// In en, this message translates to:
  /// **'Switched to {branch}'**
  String gitSwitchedTo(String branch);

  /// Git diff: shown for a binary file.
  ///
  /// In en, this message translates to:
  /// **'Binary file; the diff can’t be shown on the phone'**
  String get gitBinaryDiff;

  /// Git changes: header above the file list.
  ///
  /// In en, this message translates to:
  /// **'{count, plural, one {{count} file changed} other {{count} files changed}}'**
  String gitChangedFiles(int count);

  /// Git changes: group header for modified, added, deleted and renamed files.
  ///
  /// In en, this message translates to:
  /// **'Changes'**
  String get gitChanges;

  /// Git changes: empty state.
  ///
  /// In en, this message translates to:
  /// **'The workspace is clean, no changes'**
  String get gitClean;

  /// Git changes: group header for conflicted files; also shown instead of line counts for a conflicted file.
  ///
  /// In en, this message translates to:
  /// **'Conflicts'**
  String get gitConflicts;

  /// Git image diff: placeholder on the Now side for a deleted image.
  ///
  /// In en, this message translates to:
  /// **'Deleted'**
  String get gitDeleted;

  /// Git changes: shown in place of the branch name when HEAD is detached.
  ///
  /// In en, this message translates to:
  /// **'Detached HEAD'**
  String get gitDetachedHead;

  /// Git diff: notice above a truncated diff.
  ///
  /// In en, this message translates to:
  /// **'The diff is too long; showing only the beginning'**
  String get gitDiffTruncated;

  /// Git changes: toggle option that lists files without directories.
  ///
  /// In en, this message translates to:
  /// **'Flat'**
  String get gitFlatView;

  /// Git diff: start of a hunk header, the first line number of the change.
  ///
  /// In en, this message translates to:
  /// **'Line {line}'**
  String gitHunkLine(int line);

  /// Git image diff: label above the old image.
  ///
  /// In en, this message translates to:
  /// **'Before'**
  String get gitImageBefore;

  /// Git image diff: placeholder on the Before side for a new image.
  ///
  /// In en, this message translates to:
  /// **'New file; it didn’t exist before'**
  String get gitImageNewFile;

  /// Git image diff: label above the current image.
  ///
  /// In en, this message translates to:
  /// **'Now'**
  String get gitImageNow;

  /// Git image diff: placeholder for images over 10 MB.
  ///
  /// In en, this message translates to:
  /// **'The image is larger than 10 MB and isn’t shown on the phone'**
  String get gitImageTooLarge;

  /// Git image diff: placeholder when the image can’t be decoded.
  ///
  /// In en, this message translates to:
  /// **'This image can’t be drawn on the phone'**
  String get gitImageUndrawable;

  /// Git diff: empty state.
  ///
  /// In en, this message translates to:
  /// **'No differences'**
  String get gitNoDifferences;

  /// Git changes: shown instead of line counts for a binary file.
  ///
  /// In en, this message translates to:
  /// **'Binary'**
  String get gitStatsBinary;

  /// Git changes: shown instead of line counts for an image file.
  ///
  /// In en, this message translates to:
  /// **'Image'**
  String get gitStatsImage;

  /// Git changes: shown instead of line counts for a new empty file.
  ///
  /// In en, this message translates to:
  /// **'New File'**
  String get gitStatsNewFile;

  /// Git changes: branch card line naming the upstream branch.
  ///
  /// In en, this message translates to:
  /// **'Tracking {upstream}'**
  String gitTracking(String upstream);

  /// Git changes: toggle option that groups files by directory.
  ///
  /// In en, this message translates to:
  /// **'By Directory'**
  String get gitTreeView;

  /// Git changes: group header for untracked files.
  ///
  /// In en, this message translates to:
  /// **'Unversioned Files'**
  String get gitUnversioned;

  /// Git diff: tooltip of the top-bar button that opens the whole file.
  ///
  /// In en, this message translates to:
  /// **'View Full File'**
  String get gitViewFullFile;

  /// History: brief notice after Continue on Computer when the session was already open.
  ///
  /// In en, this message translates to:
  /// **'This session is already open on the Mac'**
  String get historyAlreadyOpen;

  /// History: notice above search results when no session matches every word.
  ///
  /// In en, this message translates to:
  /// **'No session contains all the words. Showing sessions with any of them.'**
  String get historyAnyWordNotice;

  /// History: tooltip of the grouping button while grouped by folder.
  ///
  /// In en, this message translates to:
  /// **'Grouped by folder. Tap to group by time.'**
  String get historyByFolderTip;

  /// History: tooltip of the grouping button while grouped by time.
  ///
  /// In en, this message translates to:
  /// **'Grouped by time. Tap to group by folder.'**
  String get historyByTimeTip;

  /// History: tooltip of the button that clears the search field.
  ///
  /// In en, this message translates to:
  /// **'Clear'**
  String get historyClearSearch;

  /// History: button at the bottom of a session that resumes it on the computer.
  ///
  /// In en, this message translates to:
  /// **'Continue on Mac'**
  String get historyContinueOnComputer;

  /// History More sheet: copies session ID, directory, and posse history show command for handing off to another agent.
  ///
  /// In en, this message translates to:
  /// **'Copy Handoff'**
  String get historyCopyHandoff;

  /// History More sheet: copies the CLI command to resume this session outside Posse.
  ///
  /// In en, this message translates to:
  /// **'Copy Resume Command'**
  String get historyCopyResumeCommand;

  /// History: empty state of all sessions on the computer.
  ///
  /// In en, this message translates to:
  /// **'No session history on the Mac yet'**
  String get historyEmptyComputer;

  /// History: empty state when filtered by an agent. {agent} is the agent name.
  ///
  /// In en, this message translates to:
  /// **'No {agent} session history on the Mac yet'**
  String historyEmptyComputerAgent(String agent);

  /// History: empty state in a project’s history.
  ///
  /// In en, this message translates to:
  /// **'No session history in this folder yet'**
  String get historyEmptyFolder;

  /// History: empty state in a project’s history when filtered by an agent. {agent} is the agent name.
  ///
  /// In en, this message translates to:
  /// **'No {agent} session history in this folder yet'**
  String historyEmptyFolderAgent(String agent);

  /// History: group header for sessions updated in the last 30 days.
  ///
  /// In en, this message translates to:
  /// **'Previous 30 Days'**
  String get historyLast30Days;

  /// History: group header for sessions updated in the last 7 days.
  ///
  /// In en, this message translates to:
  /// **'Previous 7 Days'**
  String get historyLast7Days;

  /// History: empty state of a search.
  ///
  /// In en, this message translates to:
  /// **'No results'**
  String get historyNoResults;

  /// History: error when the resumed session didn’t show up in time.
  ///
  /// In en, this message translates to:
  /// **'The session hasn’t appeared on the Mac yet. Look for it on Home in a moment.'**
  String get historyNotYetOpen;

  /// History: error when the computer doesn’t support history.
  ///
  /// In en, this message translates to:
  /// **'Posse on the Mac is too old. Update it to see History.'**
  String get historyOldPosse;

  /// History: group header for sessions last updated more than 30 days ago.
  ///
  /// In en, this message translates to:
  /// **'Older'**
  String get historyOlder;

  /// History: button label while the session is being resumed on the computer.
  ///
  /// In en, this message translates to:
  /// **'Opening…'**
  String get historyOpening;

  /// History: brief notice after Continue on Computer resumed the session.
  ///
  /// In en, this message translates to:
  /// **'Continued this session on the Mac'**
  String get historyResumed;

  /// History: placeholder of the search field.
  ///
  /// In en, this message translates to:
  /// **'Search sessions'**
  String get historySearchHint;

  /// History: group header for sessions updated today.
  ///
  /// In en, this message translates to:
  /// **'Today'**
  String get historyToday;

  /// History: group header (By Folder) for sessions whose folder is unknown.
  ///
  /// In en, this message translates to:
  /// **'Unknown Folder'**
  String get historyUnknownFolder;

  /// History: title of a session that has no title.
  ///
  /// In en, this message translates to:
  /// **'(Untitled)'**
  String get historyUntitled;

  /// History: action in the notice after resuming, opens the session on the phone.
  ///
  /// In en, this message translates to:
  /// **'View on Phone'**
  String get historyViewOnPhone;

  /// History: group header for sessions updated yesterday.
  ///
  /// In en, this message translates to:
  /// **'Yesterday'**
  String get historyYesterday;

  /// Address shown for a hole-punched direct QUIC connection.
  ///
  /// In en, this message translates to:
  /// **'Direct · QUIC'**
  String get homeAddressDirect;

  /// Address shown for a connection through the relay (the relay’s address is hidden).
  ///
  /// In en, this message translates to:
  /// **'Via Relay · QUIC'**
  String get homeAddressRelay;

  /// Pairing page note after scanning from the home screen failed without a specific reason.
  ///
  /// In en, this message translates to:
  /// **'Can’t connect to this Mac.'**
  String get homeCantConnect;

  /// Name used for a paired Mac when it has no name yet.
  ///
  /// In en, this message translates to:
  /// **'Mac'**
  String get homeComputerFallback;

  /// Computer list: a computer saved under several addresses, its name followed by the address to tell them apart.
  ///
  /// In en, this message translates to:
  /// **'{name} ({host})'**
  String homeComputerWithHost(String name, String host);

  /// Home: Mac pill while connecting.
  ///
  /// In en, this message translates to:
  /// **'Connecting to the Mac…'**
  String get homeConnecting;

  /// Mac list: button that disconnects from the current Mac.
  ///
  /// In en, this message translates to:
  /// **'Disconnect'**
  String get homeDisconnect;

  /// Home: Mac pill after the user disconnected, when no Mac is chosen.
  ///
  /// In en, this message translates to:
  /// **'Disconnected'**
  String get homeDisconnected;

  /// Disconnected home: title of the list of paired Macs.
  ///
  /// In en, this message translates to:
  /// **'{count, plural, one {Disconnected · {count} Mac available} other {Disconnected · {count} Macs available}}'**
  String homeDisconnectedList(int count);

  /// Home: Mac pill after the user disconnected. name is the Mac’s name.
  ///
  /// In en, this message translates to:
  /// **'{name} · Disconnected'**
  String homeDisconnectedNamed(String name);

  /// Home: Mac pill when connecting failed, when no Mac is chosen.
  ///
  /// In en, this message translates to:
  /// **'Can’t Connect'**
  String get homeFailed;

  /// Home: Mac pill when connecting failed. name is the Mac’s name.
  ///
  /// In en, this message translates to:
  /// **'{name} · Can’t Connect'**
  String homeFailedNamed(String name);

  /// Button in the dialog confirming forgetting a Mac.
  ///
  /// In en, this message translates to:
  /// **'Forget'**
  String get homeForget;

  /// Body of the dialog confirming forgetting a Mac.
  ///
  /// In en, this message translates to:
  /// **'You’ll need to scan the code again to connect to it.'**
  String get homeForgetBody;

  /// Mac actions sheet: remove this pairing.
  ///
  /// In en, this message translates to:
  /// **'Forget This Mac'**
  String get homeForgetComputer;

  /// Title of the dialog confirming forgetting a Mac. name is the Mac’s name.
  ///
  /// In en, this message translates to:
  /// **'Forget {name}?'**
  String homeForgetConfirm(String name);

  /// Home top bar: tooltip of the History button.
  ///
  /// In en, this message translates to:
  /// **'History'**
  String get homeHistoryTip;

  /// Mac list: hint under the buttons.
  ///
  /// In en, this message translates to:
  /// **'Long-press a Mac to rename or forget it'**
  String get homeLongPressHint;

  /// Home › Running: empty state.
  ///
  /// In en, this message translates to:
  /// **'No running sessions'**
  String get homeNoRunning;

  /// Home: empty state when the Mac has no workspaces.
  ///
  /// In en, this message translates to:
  /// **'Posse on the Mac has no workspaces yet'**
  String get homeNoWorkspaces;

  /// Home: Mac pill while reconnecting.
  ///
  /// In en, this message translates to:
  /// **'Connection lost, reconnecting…'**
  String get homeReconnecting;

  /// Mac list row and Settings section/toggle: view and control the Mac’s screen.
  ///
  /// In en, this message translates to:
  /// **'Remote Desktop'**
  String get homeRemoteDesktop;

  /// Home › computer list: short platform tag for a Linux server host.
  ///
  /// In en, this message translates to:
  /// **'Linux'**
  String get homeHostLinux;

  /// Home › computer list: short edition tag for a headless server host.
  ///
  /// In en, this message translates to:
  /// **'Headless'**
  String get homeHostHeadless;

  /// Home › computer list: subtitle combining a host platform or edition tag with its endpoint.
  ///
  /// In en, this message translates to:
  /// **'{tag} · {endpoint}'**
  String homeHostSubtitleWithTag(String tag, String endpoint);

  /// Host details page title and entry in the computer sheet.
  ///
  /// In en, this message translates to:
  /// **'Host Details'**
  String get hostDetailsTitle;

  /// Host details: empty state when not connected.
  ///
  /// In en, this message translates to:
  /// **'Connect to a host to inspect server details and resource usage.'**
  String get hostDetailDisconnected;

  /// Host details: notice when connected to an older host without posse.host.v1.
  ///
  /// In en, this message translates to:
  /// **'Update Posse on this host to view resource breakdown.'**
  String get hostDetailLegacyNote;

  /// Host details: loading placeholder.
  ///
  /// In en, this message translates to:
  /// **'Loading…'**
  String get hostDetailLoading;

  /// Host details: snackbar shown after copying a path or command.
  ///
  /// In en, this message translates to:
  /// **'Copied'**
  String get hostDetailCopied;

  /// Host details: server overview section header.
  ///
  /// In en, this message translates to:
  /// **'Server'**
  String get hostSectionServer;

  /// Host details: memory and terminal resources section header.
  ///
  /// In en, this message translates to:
  /// **'Resources'**
  String get hostSectionResources;

  /// Host details: row label for current transport route and latency.
  ///
  /// In en, this message translates to:
  /// **'Connection'**
  String get hostFieldConnection;

  /// Host details: edition row label.
  ///
  /// In en, this message translates to:
  /// **'Edition'**
  String get hostFieldEdition;

  /// Host details: managed headless server edition.
  ///
  /// In en, this message translates to:
  /// **'Headless Server (Managed)'**
  String get hostEditionHeadlessManaged;

  /// Host details: custom headless server edition.
  ///
  /// In en, this message translates to:
  /// **'Headless Server (Custom)'**
  String get hostEditionHeadlessCustom;

  /// Host details: full desktop Posse.app edition.
  ///
  /// In en, this message translates to:
  /// **'Posse.app (Full)'**
  String get hostEditionFull;

  /// Host details: version row label.
  ///
  /// In en, this message translates to:
  /// **'Version'**
  String get hostFieldVersion;

  /// Host details: OS and architecture row label.
  ///
  /// In en, this message translates to:
  /// **'System'**
  String get hostFieldPlatform;

  /// Host details: PID and uptime row label.
  ///
  /// In en, this message translates to:
  /// **'Process'**
  String get hostFieldProcess;

  /// Host details: process ID label.
  ///
  /// In en, this message translates to:
  /// **'PID {pid}'**
  String hostProcessPid(String pid);

  /// Host details: process uptime label.
  ///
  /// In en, this message translates to:
  /// **'up {uptime}'**
  String hostProcessUp(String uptime);

  /// Host details: daemon data directory label.
  ///
  /// In en, this message translates to:
  /// **'Data Directory'**
  String get hostFieldDataDir;

  /// Host details: combined daemon and terminal memory row label.
  ///
  /// In en, this message translates to:
  /// **'Total Memory'**
  String get hostResTotalMem;

  /// Host details: daemon footprint memory row label.
  ///
  /// In en, this message translates to:
  /// **'Daemon Memory'**
  String get hostResDaemonMem;

  /// Host details: terminal count row label.
  ///
  /// In en, this message translates to:
  /// **'Terminals'**
  String get hostResTerminals;

  /// Host details: running and total terminal counts.
  ///
  /// In en, this message translates to:
  /// **'{running} running / {total} total'**
  String hostResTerminalsCount(int running, int total);

  /// Host details: total memory used by terminal process trees.
  ///
  /// In en, this message translates to:
  /// **'Terminal Processes'**
  String get hostResTermsMem;

  /// Host details: inline loading label while collecting terminal child processes.
  ///
  /// In en, this message translates to:
  /// **'Counting…'**
  String get hostResCounting;

  /// Host details: inline empty label when an expanded terminal has no child process breakdown.
  ///
  /// In en, this message translates to:
  /// **'No child processes'**
  String get hostResNoProcs;

  /// Host details: action button to jump to the expanded terminal session.
  ///
  /// In en, this message translates to:
  /// **'Open'**
  String get hostResOpenSession;

  /// Host details: note shown when process memory tree was truncated.
  ///
  /// In en, this message translates to:
  /// **'Some deep process trees were truncated.'**
  String get hostResTruncated;

  /// Host details: grouped process name with instance count inside an expanded terminal.
  ///
  /// In en, this message translates to:
  /// **'{name} ×{count}'**
  String hostResProcGroup(String name, int count);

  /// Host details: label of the computer battery and power status row.
  ///
  /// In en, this message translates to:
  /// **'Power'**
  String get hostFieldBattery;

  /// Host details: power status when the computer battery is actively charging.
  ///
  /// In en, this message translates to:
  /// **'Charging'**
  String get hostBatteryCharging;

  /// Host details: power status when the computer is plugged into AC power and not actively charging.
  ///
  /// In en, this message translates to:
  /// **'Plugged in'**
  String get hostBatteryPlugged;

  /// Host details: power status when the computer is running on battery without AC power.
  ///
  /// In en, this message translates to:
  /// **'On battery'**
  String get hostBatteryOnBattery;

  /// Host details: uptime under one minute.
  ///
  /// In en, this message translates to:
  /// **'<1m'**
  String get hostUptimeSeconds;

  /// Host details: uptime in minutes.
  ///
  /// In en, this message translates to:
  /// **'{mins}m'**
  String hostUptimeMins(int mins);

  /// Host details: uptime in hours and minutes.
  ///
  /// In en, this message translates to:
  /// **'{hours}h {mins}m'**
  String hostUptimeHours(int hours, int mins);

  /// Host details: uptime in days and hours.
  ///
  /// In en, this message translates to:
  /// **'{days}d {hours}h'**
  String hostUptimeDays(int days, int hours);

  /// Mac actions sheet: rename this Mac.
  ///
  /// In en, this message translates to:
  /// **'Rename'**
  String get homeRename;

  /// Rename dialog: helper text under the field.
  ///
  /// In en, this message translates to:
  /// **'Only changes the name shown on this phone. Leave empty to use the Mac’s own name.'**
  String get homeRenameHelper;

  /// Rename dialog: placeholder when the Mac has no name of its own.
  ///
  /// In en, this message translates to:
  /// **'Name'**
  String get homeRenameHint;

  /// Title of the rename dialog.
  ///
  /// In en, this message translates to:
  /// **'Rename Mac'**
  String get homeRenameTitle;

  /// Mac list and disconnected home: button that scans a code to pair another Mac.
  ///
  /// In en, this message translates to:
  /// **'Scan to Add a Mac'**
  String get homeScanToAdd;

  /// Home top bar: tooltip of the Settings button.
  ///
  /// In en, this message translates to:
  /// **'Settings'**
  String get homeSettingsTip;

  /// Home: segment that lists sessions by project.
  ///
  /// In en, this message translates to:
  /// **'Projects'**
  String get homeTabProjects;

  /// Home: segment that lists all running agent sessions by status.
  ///
  /// In en, this message translates to:
  /// **'Running'**
  String get homeTabRunning;

  /// Home: banner counting sessions waiting for approval or an answer.
  ///
  /// In en, this message translates to:
  /// **'{count, plural, one {{count} session needs you} other {{count} sessions need you}}'**
  String homeWaitingBanner(int count);

  /// Home: session row detail while disconnected from the Mac.
  ///
  /// In en, this message translates to:
  /// **'Waiting to connect'**
  String get homeWaitingConnection;

  /// Key editor: placeholder of the Alt key field.
  ///
  /// In en, this message translates to:
  /// **'e.g. b, f, .'**
  String get keysAltHint;

  /// Key bar settings: built-in Alt+M key.
  ///
  /// In en, this message translates to:
  /// **'Alt + M: trigger follow-up'**
  String get keysAltM;

  /// Key editor: label of the Alt key field.
  ///
  /// In en, this message translates to:
  /// **'Alt plus which key'**
  String get keysAltWhich;

  /// Key bar settings: section title of the ordered list.
  ///
  /// In en, this message translates to:
  /// **'Key Bar'**
  String get keysBar;

  /// Key bar settings: subtitle of a built-in key.
  ///
  /// In en, this message translates to:
  /// **'Built-in'**
  String get keysBuiltin;

  /// Key bar settings: built-in Clear key.
  ///
  /// In en, this message translates to:
  /// **'Clear Input'**
  String get keysClear;

  /// Key bar settings: built-in Ctrl+C key.
  ///
  /// In en, this message translates to:
  /// **'Ctrl + C: stop the program'**
  String get keysCtrlC;

  /// Key editor: placeholder of the Ctrl key field.
  ///
  /// In en, this message translates to:
  /// **'e.g. r, d, z, l'**
  String get keysCtrlHint;

  /// Key editor: error when the Ctrl key has no control code.
  ///
  /// In en, this message translates to:
  /// **'Ctrl works only with a letter or @ [ \\ ] ^ _ ?'**
  String get keysCtrlInvalid;

  /// Key editor: label of the Ctrl key field.
  ///
  /// In en, this message translates to:
  /// **'Ctrl plus which key'**
  String get keysCtrlWhich;

  /// Key bar settings: built-in arrow key.
  ///
  /// In en, this message translates to:
  /// **'Arrow key: down'**
  String get keysDown;

  /// Key editor title for an existing key.
  ///
  /// In en, this message translates to:
  /// **'Edit Shortcut'**
  String get keysEdit;

  /// Key bar settings: built-in Enter key.
  ///
  /// In en, this message translates to:
  /// **'Return'**
  String get keysEnter;

  /// Key editor: switch for sending Return after the text.
  ///
  /// In en, this message translates to:
  /// **'Press Return After Typing'**
  String get keysEnterAfter;

  /// Key bar settings: built-in Esc key.
  ///
  /// In en, this message translates to:
  /// **'Esc: interrupt, exit'**
  String get keysEsc;

  /// Key bar settings: built-in Send File key.
  ///
  /// In en, this message translates to:
  /// **'Send File (photos, videos, files)'**
  String get keysImage;

  /// Key editor: segment for a special key such as PgUp.
  ///
  /// In en, this message translates to:
  /// **'Special'**
  String get keysKindSpecial;

  /// Key editor: segment for a text key.
  ///
  /// In en, this message translates to:
  /// **'Text'**
  String get keysKindText;

  /// Key editor: label of the key cap text field.
  ///
  /// In en, this message translates to:
  /// **'Button Label'**
  String get keysLabel;

  /// Key editor: placeholder of the key cap field. shown is the generated label.
  ///
  /// In en, this message translates to:
  /// **'Leave empty to use {shown}'**
  String keysLabelHint(String shown);

  /// Key editor: placeholder of the key cap field before anything to send is entered.
  ///
  /// In en, this message translates to:
  /// **'Leave empty to use the text'**
  String get keysLabelHintEmpty;

  /// Key bar settings: built-in arrow key.
  ///
  /// In en, this message translates to:
  /// **'Arrow key: left'**
  String get keysLeft;

  /// Key bar settings: add button, tooltip, and the editor title for a new key.
  ///
  /// In en, this message translates to:
  /// **'New Shortcut'**
  String get keysNew;

  /// Key bar settings: built-in Paste key.
  ///
  /// In en, this message translates to:
  /// **'Paste Clipboard'**
  String get keysPaste;

  /// Key bar settings: row that restores the default order.
  ///
  /// In en, this message translates to:
  /// **'Restore Default Order'**
  String get keysResetOrder;

  /// Key bar settings: subtitle of Restore Default Order.
  ///
  /// In en, this message translates to:
  /// **'Keeps custom keys'**
  String get keysResetOrderNote;

  /// Key bar settings: built-in arrow key.
  ///
  /// In en, this message translates to:
  /// **'Arrow key: right'**
  String get keysRight;

  /// Key bar settings: built-in Send Now key.
  ///
  /// In en, this message translates to:
  /// **'Ctrl + Enter: send queued messages to Claude now'**
  String get keysSendNow;

  /// Key bar settings: built-in Shift+Tab key.
  ///
  /// In en, this message translates to:
  /// **'Shift + Tab: switch mode'**
  String get keysShiftTab;

  /// Key bar settings: built-in Space key for multi-select checkboxes and paging.
  ///
  /// In en, this message translates to:
  /// **'Space: toggle selection'**
  String get keysSpace;

  /// Key editor: label of the special key choices.
  ///
  /// In en, this message translates to:
  /// **'Which Key'**
  String get keysSpecialWhich;

  /// Key bar settings: built-in Tab key.
  ///
  /// In en, this message translates to:
  /// **'Tab: complete'**
  String get keysTab;

  /// Key editor: label of the text field.
  ///
  /// In en, this message translates to:
  /// **'Text to Type'**
  String get keysText;

  /// Key editor: placeholder of the text field.
  ///
  /// In en, this message translates to:
  /// **'e.g. /compact'**
  String get keysTextHint;

  /// Key bar settings page title.
  ///
  /// In en, this message translates to:
  /// **'Terminal Shortcuts'**
  String get keysTitle;

  /// Key bar settings: what a custom text key does. text is the text.
  ///
  /// In en, this message translates to:
  /// **'Type “{text}”'**
  String keysTypeText(String text);

  /// Key bar settings: what a custom text key with Return does. text is the text.
  ///
  /// In en, this message translates to:
  /// **'Type “{text}” and press Return'**
  String keysTypeTextEnter(String text);

  /// Key bar settings: built-in arrow key.
  ///
  /// In en, this message translates to:
  /// **'Arrow key: up'**
  String get keysUp;

  /// Mermaid diagram card: error above the source. error is the reason.
  ///
  /// In en, this message translates to:
  /// **'Can’t draw the diagram: {error}'**
  String mermaidCantDraw(String error);

  /// Mermaid error: the diagram has no size.
  ///
  /// In en, this message translates to:
  /// **'The diagram has no size'**
  String get mermaidNoSize;

  /// Mermaid error: the renderer produced no SVG.
  ///
  /// In en, this message translates to:
  /// **'Pele didn’t draw an SVG'**
  String get mermaidNoSvg;

  /// Mermaid error: rendering timed out.
  ///
  /// In en, this message translates to:
  /// **'Drawing the diagram timed out'**
  String get mermaidTimeout;

  /// Pairing page title when adding another Mac.
  ///
  /// In en, this message translates to:
  /// **'Add a Mac'**
  String get pairAddTitle;

  /// Pairing page: note when camera permission is denied.
  ///
  /// In en, this message translates to:
  /// **'Posse needs camera access to scan. Allow it in Settings, or paste the pairing code.'**
  String get pairCameraDenied;

  /// Pairing page: note when the camera can’t start.
  ///
  /// In en, this message translates to:
  /// **'Can’t open the camera. You can paste the pairing code instead.'**
  String get pairCameraFailed;

  /// Pairing page: note after tapping Paste Pairing Code with an empty clipboard.
  ///
  /// In en, this message translates to:
  /// **'The clipboard is empty.'**
  String get pairClipboardEmpty;

  /// Pairing page: note after tapping Paste Pairing Code when the clipboard isn’t a code.
  ///
  /// In en, this message translates to:
  /// **'The clipboard doesn’t contain a pairing code.'**
  String get pairClipboardNotCode;

  /// Pairing page: button that connects with the typed code.
  ///
  /// In en, this message translates to:
  /// **'Connect'**
  String get pairConnect;

  /// Pairing page title on first launch.
  ///
  /// In en, this message translates to:
  /// **'Connect to Posse'**
  String get pairConnectTitle;

  /// Snack bar after connecting. name is the Mac’s name.
  ///
  /// In en, this message translates to:
  /// **'Connected to {name}'**
  String pairConnected(String name);

  /// Snack bar after connecting. name is the Mac’s name, address is host:port or “Via Relay · QUIC”.
  ///
  /// In en, this message translates to:
  /// **'Connected to {name} at {address}'**
  String pairConnectedAt(String name, String address);

  /// Pairing page: button label while connecting.
  ///
  /// In en, this message translates to:
  /// **'Connecting…'**
  String get pairConnecting;

  /// Pairing page: button that hides the manual entry field.
  ///
  /// In en, this message translates to:
  /// **'Hide'**
  String get pairHideManual;

  /// Button on the pairing page and the camera scanner: type the pairing code.
  ///
  /// In en, this message translates to:
  /// **'Enter Manually'**
  String get pairManual;

  /// Button on the pairing page and the camera scanner.
  ///
  /// In en, this message translates to:
  /// **'Paste Pairing Code'**
  String get pairPasteCode;

  /// Camera scanner: hint above the frame.
  ///
  /// In en, this message translates to:
  /// **'Point at the pairing code in Posse on your Mac'**
  String get pairScanAim;

  /// Pairing page: button that opens the camera.
  ///
  /// In en, this message translates to:
  /// **'Scan to Pair'**
  String get pairScanButton;

  /// Camera scanner: note under the frame after tapping Paste Pairing Code with an empty clipboard.
  ///
  /// In en, this message translates to:
  /// **'The clipboard is empty'**
  String get pairScanClipboardEmpty;

  /// Camera scanner: note under the frame when the clipboard isn’t a code.
  ///
  /// In en, this message translates to:
  /// **'The clipboard doesn’t contain a pairing code'**
  String get pairScanClipboardNotCode;

  /// Pairing page: detail of step 1.
  ///
  /// In en, this message translates to:
  /// **'Click the phone icon at the bottom left of the window'**
  String get pairStepOpenDetail;

  /// Pairing page: title of step 1.
  ///
  /// In en, this message translates to:
  /// **'Open Posse on your Mac'**
  String get pairStepOpenTitle;

  /// Session More sheet: closes an agent session.
  ///
  /// In en, this message translates to:
  /// **'Close Session'**
  String get sessionCloseSession;

  /// Body of the dialog confirming closing an unpinned agent session, offering to pin it before closing.
  ///
  /// In en, this message translates to:
  /// **'{agent} will be stopped. Choose “Pin and Close” to keep it in the workspace so you can resume it anytime.'**
  String sessionClosePinOfferBody(String agent);

  /// Body of the dialog confirming closing a pinned agent session.
  ///
  /// In en, this message translates to:
  /// **'{agent} will be stopped. This pinned session stays in the workspace so you can resume it anytime.'**
  String sessionClosePinnedBody(String agent);

  /// Body of the dialog confirming closing an agent session. agent is the agent’s name, e.g. Claude.
  ///
  /// In en, this message translates to:
  /// **'{agent} will be stopped and unfinished work interrupted. The conversation stays in the Mac’s session history and can be resumed on the Mac later.'**
  String sessionCloseSessionBody(String agent);

  /// Title of the dialog confirming closing an agent session.
  ///
  /// In en, this message translates to:
  /// **'Close This Session?'**
  String get sessionCloseSessionConfirm;

  /// Session More sheet: closes a plain terminal.
  ///
  /// In en, this message translates to:
  /// **'Close Terminal'**
  String get sessionCloseTerminal;

  /// Body of the dialog confirming closing a terminal. title is the terminal’s title.
  ///
  /// In en, this message translates to:
  /// **'Programs running in “{title}” will be stopped.'**
  String sessionCloseTerminalBody(String title);

  /// Title of the dialog confirming closing a terminal.
  ///
  /// In en, this message translates to:
  /// **'Close This Terminal?'**
  String get sessionCloseTerminalConfirm;

  /// Session More sheet: switch that keeps the terminal at the Mac’s size.
  ///
  /// In en, this message translates to:
  /// **'Desktop Layout'**
  String get sessionDeskLayout;

  /// Session More sheet: subtitle of Desktop Layout.
  ///
  /// In en, this message translates to:
  /// **'Shrinks to the screen width; pinch to zoom, then drag to scroll'**
  String get sessionDeskLayoutNote;

  /// Home session row: the agent waits for approval of a tool. tool is the tool name.
  ///
  /// In en, this message translates to:
  /// **'Waiting for you to approve {tool}'**
  String sessionDetailApprove(String tool);

  /// Home session row: the agent finished a turn.
  ///
  /// In en, this message translates to:
  /// **'Turn finished'**
  String get sessionDetailDone;

  /// Home session row: the terminal wasn’t restored after the Mac restarted; opening it starts it.
  ///
  /// In en, this message translates to:
  /// **'Not Restored: starts when you open it'**
  String get sessionDetailLost;

  /// Home session row: a pinned agent session that was closed to save memory; tapping it resumes the session.
  ///
  /// In en, this message translates to:
  /// **'Pinned'**
  String get sessionDetailParked;

  /// Session actions sheet: opens and resumes a parked pinned session.
  ///
  /// In en, this message translates to:
  /// **'Open Session'**
  String get sessionOpen;

  /// Session actions sheet: pins an agent session so it stays in the workspace after closing.
  ///
  /// In en, this message translates to:
  /// **'Pin Session'**
  String get sessionPin;

  /// Close confirmation sheet: pins an agent session and closes the running process.
  ///
  /// In en, this message translates to:
  /// **'Pin and Close'**
  String get sessionPinAndClose;

  /// Session actions sheet: unpins a pinned agent session.
  ///
  /// In en, this message translates to:
  /// **'Unpin Session'**
  String get sessionUnpin;

  /// Session More sheet: restarts the session in place while preserving its ID and conversation.
  ///
  /// In en, this message translates to:
  /// **'Quick Restart Session'**
  String get sessionQuickRestart;

  /// Brief notice after quick restarting a session succeeded.
  ///
  /// In en, this message translates to:
  /// **'Session restarted'**
  String get sessionRestarted;

  /// Session More sheet: opens the rename dialog for the session.
  ///
  /// In en, this message translates to:
  /// **'Rename…'**
  String get sessionRename;

  /// Title of the dialog that renames a session.
  ///
  /// In en, this message translates to:
  /// **'Rename Session'**
  String get sessionRenameTitle;

  /// Placeholder text of the session rename text field.
  ///
  /// In en, this message translates to:
  /// **'Session name'**
  String get sessionRenameHint;

  /// Helper text under the session rename text field.
  ///
  /// In en, this message translates to:
  /// **'Leave empty to use the default name.'**
  String get sessionRenameHelper;

  /// Session More sheet: clears the custom name and restores the default session title.
  ///
  /// In en, this message translates to:
  /// **'Restore Default Name'**
  String get sessionResetName;

  /// Session More sheet: copies a one-line session reference with terminal, task, and session IDs.
  ///
  /// In en, this message translates to:
  /// **'Copy Reference'**
  String get sessionCopyRef;

  /// Session More sheet: copies the terminal ID.
  ///
  /// In en, this message translates to:
  /// **'Copy Terminal ID'**
  String get sessionCopyTerminalId;

  /// Session More sheet: copies the associated task ID.
  ///
  /// In en, this message translates to:
  /// **'Copy Task ID'**
  String get sessionCopyTaskId;

  /// Session More sheet: copies the agent provider session ID.
  ///
  /// In en, this message translates to:
  /// **'Copy Session ID'**
  String get sessionCopySessionId;

  /// Copied session reference line combining session label and ID parts.
  ///
  /// In en, this message translates to:
  /// **'{name}: {parts}'**
  String sessionRefLine(String name, String parts);

  /// Session label in copied reference when both agent name and custom/session title exist.
  ///
  /// In en, this message translates to:
  /// **'{name} “{title}”'**
  String sessionRefNamed(String name, String title);

  /// Separator between terminal, task, and session parts in a copied reference.
  ///
  /// In en, this message translates to:
  /// **', '**
  String get sessionRefSeparator;

  /// Terminal ID fragment inside a copied session reference.
  ///
  /// In en, this message translates to:
  /// **'terminal {id} (posse terminal read {id})'**
  String sessionRefTerminal(String id);

  /// Task ID fragment inside a copied session reference.
  ///
  /// In en, this message translates to:
  /// **'task {id} (posse task show {id})'**
  String sessionRefTask(String id);

  /// Session ID fragment inside a copied session reference.
  ///
  /// In en, this message translates to:
  /// **'session {id} (posse history show {id})'**
  String sessionRefSession(String id);

  /// Compact swipe action button on a parked session row to resume and open it.
  ///
  /// In en, this message translates to:
  /// **'Open'**
  String get sessionSwipeOpen;

  /// Compact swipe action button on a session row to pin the session.
  ///
  /// In en, this message translates to:
  /// **'Pin'**
  String get sessionSwipePin;

  /// Compact swipe action button on a session row to unpin the session.
  ///
  /// In en, this message translates to:
  /// **'Unpin'**
  String get sessionSwipeUnpin;

  /// Home session row: an idle agent without a saved chat, only the terminal can be viewed.
  ///
  /// In en, this message translates to:
  /// **'Terminal only'**
  String get sessionDetailTerminalOnly;

  /// Home session row: the agent is running a tool. tool is the tool name.
  ///
  /// In en, this message translates to:
  /// **'Using {tool}'**
  String sessionDetailUsing(String tool);

  /// Home session row: the agent is waiting for the user.
  ///
  /// In en, this message translates to:
  /// **'Waiting for you'**
  String get sessionDetailWaiting;

  /// Session More sheet: row that opens the session’s images and videos.
  ///
  /// In en, this message translates to:
  /// **'Images & Videos'**
  String get sessionMedia;

  /// New Session sheet title and the home tooltip of its button.
  ///
  /// In en, this message translates to:
  /// **'New Session'**
  String get sessionNew;

  /// New Session: workspace row when the Mac has none.
  ///
  /// In en, this message translates to:
  /// **'No workspaces yet'**
  String get sessionNoWorkspaces;

  /// New Session: button when Terminal is chosen.
  ///
  /// In en, this message translates to:
  /// **'Open Terminal'**
  String get sessionOpenTerminal;

  /// New Session: label above the agent choices.
  ///
  /// In en, this message translates to:
  /// **'Open With'**
  String get sessionOpenWith;

  /// New Session: title of the workspace picker sheet.
  ///
  /// In en, this message translates to:
  /// **'Which Workspace'**
  String get sessionPickWorkspace;

  /// New Session: placeholder of the first message field.
  ///
  /// In en, this message translates to:
  /// **'First message (optional)'**
  String get sessionPromptHint;

  /// New Session: button when an agent is chosen. agent is the agent’s name.
  ///
  /// In en, this message translates to:
  /// **'Start Chat with {agent}'**
  String sessionStartChat(String agent);

  /// New Session: button label while starting.
  ///
  /// In en, this message translates to:
  /// **'Starting…'**
  String get sessionStarting;

  /// Session status: the main session is idle while scheduled or background tasks remain active.
  ///
  /// In en, this message translates to:
  /// **'Background Wait'**
  String get sessionStateBackground;

  /// Session status: the agent is idle.
  ///
  /// In en, this message translates to:
  /// **'Idle'**
  String get sessionStateIdle;

  /// Session status: the agent is starting.
  ///
  /// In en, this message translates to:
  /// **'Starting'**
  String get sessionStateStarting;

  /// Session status: waiting for the agents it dispatched.
  ///
  /// In en, this message translates to:
  /// **'Waiting on Tasks'**
  String get sessionStateTasks;

  /// Session status: finished a turn the user hasn’t looked at.
  ///
  /// In en, this message translates to:
  /// **'Turn finished, not seen yet'**
  String get sessionStateUnread;

  /// Session status: the agent is waiting for approval or an answer.
  ///
  /// In en, this message translates to:
  /// **'Needs You'**
  String get sessionStateWaiting;

  /// Session status: the agent is working.
  ///
  /// In en, this message translates to:
  /// **'Working'**
  String get sessionStateWorking;

  /// A plain terminal (no agent): session row detail and the choice in New Session.
  ///
  /// In en, this message translates to:
  /// **'Terminal'**
  String get sessionTerminal;

  /// Session More sheet: row that opens the skills and tools the session used.
  ///
  /// In en, this message translates to:
  /// **'Skills & Tools'**
  String get sessionTools;

  /// New Session: title of the workspace section.
  ///
  /// In en, this message translates to:
  /// **'Workspace'**
  String get sessionWorkspace;

  /// Settings: section title for the app version and updates.
  ///
  /// In en, this message translates to:
  /// **'About'**
  String get settingsAbout;

  /// Settings: section title for the theme.
  ///
  /// In en, this message translates to:
  /// **'Appearance'**
  String get settingsAppearance;

  /// Settings: section title for the chat view.
  ///
  /// In en, this message translates to:
  /// **'Chat'**
  String get settingsChat;

  /// Settings › About: Check for Updates failed.
  ///
  /// In en, this message translates to:
  /// **'Check failed. Try again later.'**
  String get settingsCheckFailed;

  /// Settings › About: row that checks for a new version.
  ///
  /// In en, this message translates to:
  /// **'Check for Updates'**
  String get settingsCheckUpdate;

  /// Settings: section title for the paired Macs.
  ///
  /// In en, this message translates to:
  /// **'Mac'**
  String get settingsComputer;

  /// Settings › Remote Desktop: control mode where taps land where you touch.
  ///
  /// In en, this message translates to:
  /// **'Direct Touch'**
  String get settingsDeskDirect;

  /// Settings › Remote Desktop: note for Direct Touch.
  ///
  /// In en, this message translates to:
  /// **'Tap directly to click, long-press to drag, 1-finger pans when zoomed.'**
  String get settingsDeskDirectNote;

  /// Settings › Remote Desktop: Mac login passwords saved for unlocking.
  ///
  /// In en, this message translates to:
  /// **'Saved Mac Passwords'**
  String get settingsDeskPasswords;

  /// Settings › Saved Mac Passwords: subtitle counting saved passwords.
  ///
  /// In en, this message translates to:
  /// **'{count, plural, one {Login password saved for {count} Mac} other {Login passwords saved for {count} Macs}}'**
  String settingsDeskPasswordsCount(int count);

  /// Settings › Saved Mac Passwords: button that removes them all.
  ///
  /// In en, this message translates to:
  /// **'Forget All'**
  String get settingsDeskPasswordsForget;

  /// Settings › Saved Mac Passwords: subtitle when none are saved.
  ///
  /// In en, this message translates to:
  /// **'No saved passwords'**
  String get settingsDeskPasswordsNone;

  /// Settings › Remote Desktop: scroll direction where content moves with your fingers.
  ///
  /// In en, this message translates to:
  /// **'Natural'**
  String get settingsDeskScrollNatural;

  /// Settings › Remote Desktop: note for Natural scroll direction.
  ///
  /// In en, this message translates to:
  /// **'Content moves with your fingers.'**
  String get settingsDeskScrollNaturalNote;

  /// Settings › Remote Desktop: scroll direction opposite to finger movement.
  ///
  /// In en, this message translates to:
  /// **'Reverse'**
  String get settingsDeskScrollReverse;

  /// Settings › Remote Desktop: note for Reverse scroll direction.
  ///
  /// In en, this message translates to:
  /// **'Swipe down to scroll down.'**
  String get settingsDeskScrollReverseNote;

  /// Settings › Remote Desktop: label for the two-finger scroll direction setting.
  ///
  /// In en, this message translates to:
  /// **'Two-Finger Scroll Direction'**
  String get settingsDeskScrollTitle;

  /// Settings › Remote Desktop: control mode where the screen acts as a trackpad.
  ///
  /// In en, this message translates to:
  /// **'Trackpad'**
  String get settingsDeskTrackpad;

  /// Settings › Remote Desktop: note for Trackpad.
  ///
  /// In en, this message translates to:
  /// **'1-finger moves pointer, tap to click, 3-finger drags.'**
  String get settingsDeskTrackpadNote;

  /// Settings › Chat: switch.
  ///
  /// In en, this message translates to:
  /// **'Expand Tool Calls by Default'**
  String get settingsExpandTools;

  /// Settings › Terminal: sample text drawn at the chosen font size.
  ///
  /// In en, this message translates to:
  /// **'the agent is running Claude Code'**
  String get settingsFontSample;

  /// Settings › Terminal: font size slider label.
  ///
  /// In en, this message translates to:
  /// **'Font Size'**
  String get settingsFontSize;

  /// Settings: section title for the home screen.
  ///
  /// In en, this message translates to:
  /// **'Home'**
  String get settingsHome;

  /// Settings › Terminal: row that opens the key bar settings.
  ///
  /// In en, this message translates to:
  /// **'Shortcuts'**
  String get settingsKeys;

  /// Settings › Terminal › Shortcuts: subtitle counting custom keys.
  ///
  /// In en, this message translates to:
  /// **'{count, plural, one {{count} custom key} other {{count} custom keys}}'**
  String settingsKeysCustom(int count);

  /// Settings › Language: option that follows the phone's language.
  ///
  /// In en, this message translates to:
  /// **'System'**
  String get settingsLanguageSystem;

  /// Settings: title of the section that picks the app language.
  ///
  /// In en, this message translates to:
  /// **'Language'**
  String get settingsLanguageTitle;

  /// Settings › Mac: row title when no Mac is connected.
  ///
  /// In en, this message translates to:
  /// **'Not Connected'**
  String get settingsNotConnected;

  /// Settings › Open Sessions In: chat view.
  ///
  /// In en, this message translates to:
  /// **'Chat'**
  String get settingsOpenChat;

  /// Settings: section title choosing whether a session opens in chat or terminal.
  ///
  /// In en, this message translates to:
  /// **'Open Sessions In'**
  String get settingsOpenFirst;

  /// Settings › Open Sessions In: terminal view.
  ///
  /// In en, this message translates to:
  /// **'Terminal'**
  String get settingsOpenTerminal;

  /// Settings › Mac: subtitle counting paired Macs.
  ///
  /// In en, this message translates to:
  /// **'{count, plural, one {{count} Mac paired} other {{count} Macs paired}}'**
  String settingsPairedCount(int count);

  /// Settings › Home: switch.
  ///
  /// In en, this message translates to:
  /// **'Show Branch and Path for Projects'**
  String get settingsProjectMeta;

  /// Settings › Notifications: note when the system permission is denied.
  ///
  /// In en, this message translates to:
  /// **'Some enabled notification or badge options are blocked by iOS. Allow them in System Settings.'**
  String get settingsPushDenied;

  /// Settings › Notifications: switch for notifications when an agent finishes a turn the user hasn't seen.
  ///
  /// In en, this message translates to:
  /// **'When an agent finishes'**
  String get settingsPushDone;

  /// Settings › Notifications: note when registering for push failed.
  ///
  /// In en, this message translates to:
  /// **'Couldn’t sign up for notifications. Try again after reconnecting.'**
  String get settingsPushFailed;

  /// Settings › Notifications: note when the connected Mac has no relay.
  ///
  /// In en, this message translates to:
  /// **'Configure Relay in Posse › Mobile on your computer first.'**
  String get settingsPushNoRelay;

  /// Settings › Notifications: note when the Mac doesn't support push.
  ///
  /// In en, this message translates to:
  /// **'Update Posse on this Mac to control notifications and badges independently.'**
  String get settingsPushOldComputer;

  /// Settings › Notifications: note when push is working.
  ///
  /// In en, this message translates to:
  /// **'Pushes when the app is in background and your Mac is idle.'**
  String get settingsPushOn;

  /// Settings › Notifications: independent app icon badge switch.
  ///
  /// In en, this message translates to:
  /// **'App Icon Badge'**
  String get settingsPushBadge;

  /// Settings › Notifications: relay does not support badge-only pushes.
  ///
  /// In en, this message translates to:
  /// **'Relay doesn’t support badge-only updates yet. Update or reconnect.'**
  String get settingsPushOldRelay;

  /// Settings › Notifications: open the iOS notification settings.
  ///
  /// In en, this message translates to:
  /// **'Open System Settings'**
  String get settingsPushSystemSettings;

  /// Settings: section title for push notifications.
  ///
  /// In en, this message translates to:
  /// **'Notifications'**
  String get settingsPushTitle;

  /// Settings: section title for staying connected while the app is in the background (iOS).
  ///
  /// In en, this message translates to:
  /// **'Background'**
  String get settingsBackgroundTitle;

  /// Settings › Background: switch that keeps the connection alive indefinitely while the app is in the background.
  ///
  /// In en, this message translates to:
  /// **'Stay Connected in Background'**
  String get settingsBackgroundKeep;

  /// Settings › Background: note when the switch is off.
  ///
  /// In en, this message translates to:
  /// **'Disconnects about 30s after leaving the app.'**
  String get settingsBackgroundKeepOff;

  /// Settings › Background: note when the switch is on.
  ///
  /// In en, this message translates to:
  /// **'Uses more battery.'**
  String get settingsBackgroundKeepOn;

  /// Settings › Notifications: note before the phone has connected to a Mac.
  ///
  /// In en, this message translates to:
  /// **'Takes effect once connected to a Mac.'**
  String get settingsPushUnknown;

  /// Settings › Notifications: switch for notifications when an agent waits for the user.
  ///
  /// In en, this message translates to:
  /// **'When an agent needs you'**
  String get settingsPushWaiting;

  /// Settings › Chat: switch.
  ///
  /// In en, this message translates to:
  /// **'Show Thinking'**
  String get settingsShowReasoning;

  /// Settings: section title for the terminal.
  ///
  /// In en, this message translates to:
  /// **'Terminal'**
  String get settingsTerminal;

  /// Settings › Appearance: dark theme.
  ///
  /// In en, this message translates to:
  /// **'Dark'**
  String get settingsThemeDark;

  /// Settings › Appearance: light theme.
  ///
  /// In en, this message translates to:
  /// **'Light'**
  String get settingsThemeLight;

  /// Settings › Appearance: follow the phone’s appearance.
  ///
  /// In en, this message translates to:
  /// **'System'**
  String get settingsThemeSystem;

  /// Settings page title.
  ///
  /// In en, this message translates to:
  /// **'Settings'**
  String get settingsTitle;

  /// Settings › About: result of Check for Updates.
  ///
  /// In en, this message translates to:
  /// **'Up to Date'**
  String get settingsUpToDate;

  /// Settings › About: row that opens the update sheet.
  ///
  /// In en, this message translates to:
  /// **'Update to {version} ({build})'**
  String settingsUpdateTo(String version, String build);

  /// Settings › About: the installed version and build number.
  ///
  /// In en, this message translates to:
  /// **'{version} ({build})'**
  String settingsVersionBuild(String version, String build);

  /// Settings › Home: switch.
  ///
  /// In en, this message translates to:
  /// **'Show Branch for Workspaces'**
  String get settingsWorkspaceMeta;

  /// Settings › Built-in Tailscale: collapsible section title for optional fields.
  ///
  /// In en, this message translates to:
  /// **'Advanced'**
  String get tailscaleAdvanced;

  /// Settings › Built-in Tailscale: label for the one-time pre-authentication key field.
  ///
  /// In en, this message translates to:
  /// **'Auth Key (optional)'**
  String get tailscaleAuthKey;

  /// Settings › Built-in Tailscale: helper note under the auth key field.
  ///
  /// In en, this message translates to:
  /// **'One-time login only; never saved to disk.'**
  String get tailscaleAuthKeyNote;

  /// Settings › Built-in Tailscale: placeholder for the one-time auth key field.
  ///
  /// In en, this message translates to:
  /// **'tskey-auth-…'**
  String get tailscaleAuthKeyPlaceholder;

  /// Settings › Built-in Tailscale: label for the custom coordination server URL field.
  ///
  /// In en, this message translates to:
  /// **'Control Server URL (Headscale)'**
  String get tailscaleControlUrl;

  /// Settings › Built-in Tailscale: placeholder for the custom coordination server URL field.
  ///
  /// In en, this message translates to:
  /// **'Leave blank for official Tailscale'**
  String get tailscaleControlUrlPlaceholder;

  /// Settings › Built-in Tailscale: button to copy the browser sign-in URL.
  ///
  /// In en, this message translates to:
  /// **'Copy Login Link'**
  String get tailscaleCopyLoginUrl;

  /// Settings › Built-in Tailscale: shows the active peer route when connected via built-in Tailscale.
  ///
  /// In en, this message translates to:
  /// **'Current route: {route}'**
  String tailscaleCurrentRoute(String route);

  /// Settings › Built-in Tailscale: switch label to disable binding sockets directly to physical interfaces.
  ///
  /// In en, this message translates to:
  /// **'Follow system proxy / VPN routing'**
  String get tailscaleDisableBind;

  /// Settings › Built-in Tailscale: main switch label.
  ///
  /// In en, this message translates to:
  /// **'Enable Built-in Tailscale'**
  String get tailscaleEnable;

  /// Settings › Built-in Tailscale: status label when an error occurred.
  ///
  /// In en, this message translates to:
  /// **'Error'**
  String get tailscaleError;

  /// Settings › Built-in Tailscale: fallback error message for unexpected native failures.
  ///
  /// In en, this message translates to:
  /// **'Built-in Tailscale operation failed. Try again.'**
  String get tailscaleErrorGeneric;

  /// Settings › Built-in Tailscale: error message when an operation requires a running node.
  ///
  /// In en, this message translates to:
  /// **'The built-in Tailscale node is not running.'**
  String get tailscaleErrorNotRunning;

  /// Settings › Built-in Tailscale: error message when native storage directory lookup fails.
  ///
  /// In en, this message translates to:
  /// **'Couldn’t access the local Tailscale state directory.'**
  String get tailscaleErrorStateDir;

  /// Settings › Built-in Tailscale: error message when built-in Tailscale is unsupported.
  ///
  /// In en, this message translates to:
  /// **'Built-in Tailscale is not available on this device.'**
  String get tailscaleErrorUnavailable;

  /// Settings › Built-in Tailscale: label for the custom Tailscale hostname field.
  ///
  /// In en, this message translates to:
  /// **'Node Name'**
  String get tailscaleHostname;

  /// Settings › Built-in Tailscale: placeholder for the custom Tailscale hostname field.
  ///
  /// In en, this message translates to:
  /// **'Default: posse-mobile'**
  String get tailscaleHostnamePlaceholder;

  /// Settings › Built-in Tailscale: error shown when the auth URL fails validation.
  ///
  /// In en, this message translates to:
  /// **'The login link is not a valid http/https URL.'**
  String get tailscaleInvalidAuthUrl;

  /// Settings › Built-in Tailscale: error shown when the custom control server URL is invalid.
  ///
  /// In en, this message translates to:
  /// **'Control Server URL must be a valid http/https address.'**
  String get tailscaleInvalidControlUrl;

  /// Settings › Built-in Tailscale: status label when admin machine approval is pending.
  ///
  /// In en, this message translates to:
  /// **'Awaiting Approval'**
  String get tailscaleNeedsApproval;

  /// Settings › Built-in Tailscale: helper note when admin machine approval is pending.
  ///
  /// In en, this message translates to:
  /// **'Approve this device in the Tailscale admin console to finish connecting.'**
  String get tailscaleNeedsApprovalNote;

  /// Settings › Built-in Tailscale: status label when browser authentication is needed.
  ///
  /// In en, this message translates to:
  /// **'Sign In Required'**
  String get tailscaleNeedsLogin;

  /// Settings › Built-in Tailscale: explanation shown when built-in Tailscale is off.
  ///
  /// In en, this message translates to:
  /// **'Built-in node that doesn’t take the system VPN slot.'**
  String get tailscaleNote;

  /// Settings › Built-in Tailscale: status label when disabled.
  ///
  /// In en, this message translates to:
  /// **'Off'**
  String get tailscaleOff;

  /// Settings › Built-in Tailscale: button to open the Tailscale sign-in link in the browser.
  ///
  /// In en, this message translates to:
  /// **'Open Login Page'**
  String get tailscaleOpenLogin;

  /// Settings › Built-in Tailscale: error shown when launching the external browser fails.
  ///
  /// In en, this message translates to:
  /// **'Couldn’t open the login link in the browser.'**
  String get tailscaleOpenLoginFailed;

  /// Settings › Built-in Tailscale: button to request a fresh login link.
  ///
  /// In en, this message translates to:
  /// **'Refresh Link'**
  String get tailscaleRefreshLogin;

  /// Settings › Built-in Tailscale: destructive button to log out and wipe local node state.
  ///
  /// In en, this message translates to:
  /// **'Reset Node Identity'**
  String get tailscaleReset;

  /// Settings › Built-in Tailscale: confirmation dialog body before resetting node identity.
  ///
  /// In en, this message translates to:
  /// **'This logs out the built-in Tailscale node, clears its local keys and state, and turns it off. You will need to sign in again.'**
  String get tailscaleResetBody;

  /// Settings › Built-in Tailscale: confirmation dialog title before resetting node identity.
  ///
  /// In en, this message translates to:
  /// **'Reset Built-in Tailscale Identity?'**
  String get tailscaleResetConfirm;

  /// Settings › Built-in Tailscale: warning when local state was cleared but remote logout failed.
  ///
  /// In en, this message translates to:
  /// **'Local state was cleared, but remote logout failed: {reason}'**
  String tailscaleResetLocalOnly(String reason);

  /// Settings › Built-in Tailscale: status label when the node is connected.
  ///
  /// In en, this message translates to:
  /// **'Connected'**
  String get tailscaleRunning;

  /// Settings › Built-in Tailscale: brief notice after saving advanced settings.
  ///
  /// In en, this message translates to:
  /// **'Settings saved'**
  String get tailscaleSaved;

  /// Settings › Built-in Tailscale: status label while the node is starting.
  ///
  /// In en, this message translates to:
  /// **'Starting'**
  String get tailscaleStarting;

  /// Settings › Built-in Tailscale: status label when stopped.
  ///
  /// In en, this message translates to:
  /// **'Stopped'**
  String get tailscaleStopped;

  /// Settings: section and screen title for the embedded Tailscale node.
  ///
  /// In en, this message translates to:
  /// **'Built-in Tailscale'**
  String get tailscaleTitle;

  /// Terminal: notice when a tapped link can’t be opened.
  ///
  /// In en, this message translates to:
  /// **'Can’t open this link: {url}'**
  String terminalCantOpenLink(String url);

  /// Terminal: notice after tapping Paste with nothing usable.
  ///
  /// In en, this message translates to:
  /// **'The clipboard has no text or image'**
  String get terminalClipboardEmpty;

  /// Single-line copy: join the selected rows without a separator.
  ///
  /// In en, this message translates to:
  /// **'Join without spaces'**
  String get terminalCopyJoinDirectly;

  /// Single-line copy: join the selected rows with one space at each break.
  ///
  /// In en, this message translates to:
  /// **'Join with spaces'**
  String get terminalCopyJoinWithSpace;

  /// Terminal copy option that preserves the selected line breaks.
  ///
  /// In en, this message translates to:
  /// **'Keep line breaks'**
  String get terminalCopyKeepLineBreaks;

  /// Terminal copy preview title for selections with line breaks.
  ///
  /// In en, this message translates to:
  /// **'Copy selection'**
  String get terminalCopySelection;

  /// Selection bar action that inserts selected terminal text into the draft input box.
  ///
  /// In en, this message translates to:
  /// **'To input'**
  String get terminalInsertToInput;

  /// Terminal: notice when the terminal process ended.
  ///
  /// In en, this message translates to:
  /// **'The terminal has exited'**
  String get terminalExited;

  /// Terminal key bar: key cap of the key that clears the input.
  ///
  /// In en, this message translates to:
  /// **'Clear'**
  String get terminalKeyClear;

  /// Terminal key bar: key cap of the Space key.
  ///
  /// In en, this message translates to:
  /// **'Space'**
  String get terminalKeySpace;

  /// Terminal: notice after tapping a path outside the workspace.
  ///
  /// In en, this message translates to:
  /// **'This file isn’t in the current workspace and can’t be opened on the phone'**
  String get terminalNotInWorkspace;

  /// Terminal key bar: accessibility label of the Send File key.
  ///
  /// In en, this message translates to:
  /// **'Send File'**
  String get terminalSendFile;

  /// Terminal key bar: accessibility label of the Send Now key.
  ///
  /// In en, this message translates to:
  /// **'Send Now'**
  String get terminalSendNow;

  /// Terminal More sheet: switch to the chat view.
  ///
  /// In en, this message translates to:
  /// **'Switch to Chat'**
  String get terminalSwitchToChat;

  /// Relative time of a day or more; count is days.
  ///
  /// In en, this message translates to:
  /// **'{count, plural, one {{count} day ago} other {{count} days ago}}'**
  String timeDaysAgo(int count);

  /// Relative time under one day; count is hours.
  ///
  /// In en, this message translates to:
  /// **'{count, plural, other {{count} hr ago}}'**
  String timeHoursAgo(int count);

  /// Relative time under one minute (history list, Plan Usage, media).
  ///
  /// In en, this message translates to:
  /// **'Just now'**
  String get timeJustNow;

  /// Relative time under one hour; count is minutes.
  ///
  /// In en, this message translates to:
  /// **'{count, plural, other {{count} min ago}}'**
  String timeMinutesAgo(int count);

  /// Update sheet (Android): note under the button.
  ///
  /// In en, this message translates to:
  /// **'Your pairings are kept. The first time, allow Posse to install apps in Settings.'**
  String get updateAndroidNote;

  /// Update sheet (Android): error when the downloaded package is in an unexpected place.
  ///
  /// In en, this message translates to:
  /// **'Can’t open the installer: the package isn’t in the update folder'**
  String get updateBadPackage;

  /// Home update banner. version and build are the new release’s.
  ///
  /// In en, this message translates to:
  /// **'New version {version} ({build})'**
  String updateBanner(String version, String build);

  /// Update sheet: build number of the new release.
  ///
  /// In en, this message translates to:
  /// **'Build {build}'**
  String updateBuild(String build);

  /// Update sheet: install button.
  ///
  /// In en, this message translates to:
  /// **'Update'**
  String get updateButton;

  /// Update sheet (Android): error when the system installer can’t be opened.
  ///
  /// In en, this message translates to:
  /// **'Can’t open the installer. Try again later.'**
  String get updateCantInstall;

  /// Update sheet: the installed version.
  ///
  /// In en, this message translates to:
  /// **'Current {version} ({build})'**
  String updateCurrent(String version, String build);

  /// Update sheet: error when the download fails.
  ///
  /// In en, this message translates to:
  /// **'Download failed. Try again later.'**
  String get updateDownloadFailed;

  /// Update sheet (Android): button label while downloading.
  ///
  /// In en, this message translates to:
  /// **'Downloading…'**
  String get updateDownloading;

  /// Update sheet (Android): button label with progress.
  ///
  /// In en, this message translates to:
  /// **'Downloading {percent}%'**
  String updateDownloadingPercent(int percent);

  /// Update sheet (Android): error when installing apps isn’t allowed.
  ///
  /// In en, this message translates to:
  /// **'Allow Posse to install apps in Settings to update'**
  String get updateInstallDenied;

  /// Update sheet (iOS): note under the button.
  ///
  /// In en, this message translates to:
  /// **'Downloads in the background; check progress on the Home Screen icon. Your pairings are kept.'**
  String get updateIosNote;

  /// Update sheet (Android): button label when the download finished.
  ///
  /// In en, this message translates to:
  /// **'Opening installer…'**
  String get updateOpening;

  /// Update sheet (iOS): button label while asking the system to install.
  ///
  /// In en, this message translates to:
  /// **'Requesting installation…'**
  String get updateRequesting;

  /// Home update banner: tooltip of the dismiss button.
  ///
  /// In en, this message translates to:
  /// **'Don’t remind me about this version'**
  String get updateSkip;

  /// Update sheet title.
  ///
  /// In en, this message translates to:
  /// **'New Version {version}'**
  String updateTitle(String version);

  /// Upload progress bar while sending files. index is the current one (from 1), count the total.
  ///
  /// In en, this message translates to:
  /// **'{count, plural, =0 {Sending file} =1 {Sending file} other {Sending file {index}/{count}}}'**
  String uploadSendingFile(int count, int index);

  /// Upload progress bar while sending images. index is the current one (from 1), count the total.
  ///
  /// In en, this message translates to:
  /// **'{count, plural, =0 {Sending image} =1 {Sending image} other {Sending image {index}/{count}}}'**
  String uploadSendingImage(int count, int index);

  /// Plan Usage: Grok’s Auto pool on a cursor.com subscription.
  ///
  /// In en, this message translates to:
  /// **'Grok Models'**
  String get usageGrokModels;

  /// Plan Usage home card: compact label for Grok’s Auto pool on a cursor.com subscription.
  ///
  /// In en, this message translates to:
  /// **'Grok'**
  String get usageGrokModelsShort;

  /// Plan Usage sheet: separator between items in usageShares.
  ///
  /// In en, this message translates to:
  /// **', '**
  String get usageListSeparator;

  /// Plan Usage sheet: a pool’s window, e.g. “Fable Weekly”.
  ///
  /// In en, this message translates to:
  /// **'{name} {window}'**
  String usageNamedWindow(String name, String window);

  /// Plan Usage sheet: error when refreshing without a connection.
  ///
  /// In en, this message translates to:
  /// **'The computer isn’t connected'**
  String get usageNotConnected;

  /// Plan Usage sheet: error when the computer can’t refresh usage.
  ///
  /// In en, this message translates to:
  /// **'Posse on the computer is too old. Update it to refresh.'**
  String get usageOldPosse;

  /// Plan usage details: compact button opening the official Google One AI credits activity page.
  ///
  /// In en, this message translates to:
  /// **'Activity'**
  String get usageAICreditActivity;

  /// Plan usage details: remaining Antigravity AI credits with optional age of the reading.
  ///
  /// In en, this message translates to:
  /// **'AI credits remaining {count}{stale}'**
  String usageAICreditBalance(int count, String stale);

  /// Plan Usage sheet: on-demand money spent; stale is usageStaleReading or empty.
  ///
  /// In en, this message translates to:
  /// **'On-demand usage {used}{stale}'**
  String usageOnDemand(String used, String stale);

  /// Plan Usage sheet: on-demand money spent with a limit; stale is usageStaleReading or empty.
  ///
  /// In en, this message translates to:
  /// **'On-demand usage {used}, limit {limit}{stale}'**
  String usageOnDemandLimited(String used, String limit, String stale);

  /// Plan Usage: Grok’s API pool on a cursor.com subscription.
  ///
  /// In en, this message translates to:
  /// **'Other Models'**
  String get usageOtherModels;

  /// Plan Usage home card: compact label for Grok’s API pool on a cursor.com subscription.
  ///
  /// In en, this message translates to:
  /// **'Other'**
  String get usageOtherModelsShort;

  /// Plan Usage: replaces “/mo” in a plan’s monthly price.
  ///
  /// In en, this message translates to:
  /// **'/mo'**
  String get usagePerMonth;

  /// Plan Usage home card: Codex reading is more than five minutes old.
  ///
  /// In en, this message translates to:
  /// **'Old reading'**
  String get usageOldValue;

  /// Plan Usage: an expired Codex window has no current reading; replaces its percentage.
  ///
  /// In en, this message translates to:
  /// **'Pending update'**
  String get usagePendingUpdate;

  /// Plan Usage: Codex usage is being read.
  ///
  /// In en, this message translates to:
  /// **'Updating…'**
  String get usageReading;

  /// Plan Usage: Codex online queries are disabled on the computer.
  ///
  /// In en, this message translates to:
  /// **'Online queries are off. Showing the last reading.'**
  String get usageQueryDisabled;

  /// Plan Usage: Codex login is missing, expired or unsupported; directs the user to log in again.
  ///
  /// In en, this message translates to:
  /// **'On your computer, run codex login and sign in with ChatGPT, then refresh usage.'**
  String get usageCodexLoginRequired;

  /// Plan Usage: Codex keyring, auto and ephemeral credential storage cannot be read.
  ///
  /// In en, this message translates to:
  /// **'Codex usage requires file login storage. Set cli_auth_credentials_store to file on your computer, then run codex login again.'**
  String get usageCodexFileStorageRequired;

  /// Plan Usage: main Codex usage succeeded but reset credit details failed.
  ///
  /// In en, this message translates to:
  /// **'Usage updated, but reset card details couldn’t be read. Showing the last card reading; try refreshing later.'**
  String get usageCodexDetailsFailed;

  /// Plan Usage: Codex usage read failed; previous readings remain visible if available.
  ///
  /// In en, this message translates to:
  /// **'Couldn’t update Codex usage. Try again later.'**
  String get usageCodexReadFailed;

  /// Plan Usage: Codex reading is more than five minutes old; time is the age of the last successful reading.
  ///
  /// In en, this message translates to:
  /// **'Old reading · {time}'**
  String usageOldReading(String time);

  /// Plan Usage sheet: second line under a pool’s reset time, the age of that pool’s own reading.
  ///
  /// In en, this message translates to:
  /// **'Reading from {time}'**
  String usageReadingFrom(String time);

  /// Plan Usage sheet: segmented option showing remaining percentages.
  ///
  /// In en, this message translates to:
  /// **'Remaining'**
  String get usageRemaining;

  /// Plan Usage sheet: Codex reset cards.
  ///
  /// In en, this message translates to:
  /// **'{count, plural, one {{count} reset card} other {{count} reset cards}}{stale}'**
  String usageResetCards(int count, String stale);

  /// Plan Usage sheet: Codex reset cards with the earliest expiry date.
  ///
  /// In en, this message translates to:
  /// **'{count, plural, one {{count} reset card} other {{count} reset cards}}, earliest expires {date}{stale}'**
  String usageResetCardsExpiring(int count, String date, String stale);

  /// Plan Usage: the window’s reset time has passed.
  ///
  /// In en, this message translates to:
  /// **'Already reset'**
  String get usageResetDone;

  /// Plan Usage: when a window resets, a day or more away; date is a date and time such as Oct 23 18:04.
  ///
  /// In en, this message translates to:
  /// **'Resets {date}'**
  String usageResetsAt(String date);

  /// Plan Usage: when a window resets, whole hours under a day; count is hours.
  ///
  /// In en, this message translates to:
  /// **'{count, plural, other {Resets in {count} hr}}'**
  String usageResetsInHours(int count);

  /// Plan Usage: when a window resets, under a day; hours and minutes are numbers.
  ///
  /// In en, this message translates to:
  /// **'Resets in {hours} hr {minutes} min'**
  String usageResetsInHoursMinutes(int hours, int minutes);

  /// Plan Usage: when a window resets, under one hour; count is minutes.
  ///
  /// In en, this message translates to:
  /// **'{count, plural, other {Resets in {count} min}}'**
  String usageResetsInMinutes(int count);

  /// Plan Usage sheet: where this week’s Claude usage went; shares is a list like “Claude Code 92%”.
  ///
  /// In en, this message translates to:
  /// **'This week’s usage: {shares}{stale}'**
  String usageShares(String shares, String stale);

  /// Plan Usage sheet: percentage after a bar; kind is Used or Remaining, percent includes %.
  ///
  /// In en, this message translates to:
  /// **'{kind} {percent}'**
  String usageShownPercent(String kind, String percent);

  /// Plan Usage sheet: appended to a fact from an older reading; time is a relative time.
  ///
  /// In en, this message translates to:
  /// **' (reading from {time})'**
  String usageStaleReading(String time);

  /// Plan Usage sheet: title.
  ///
  /// In en, this message translates to:
  /// **'Plan Usage'**
  String get usageTitle;

  /// Plan Usage sheet: segmented option showing used percentages.
  ///
  /// In en, this message translates to:
  /// **'Used'**
  String get usageUsed;

  /// Plan Usage: daily limit window.
  ///
  /// In en, this message translates to:
  /// **'Daily'**
  String get usageWindowDay;

  /// Plan Usage card: short name of the daily window.
  ///
  /// In en, this message translates to:
  /// **'1d'**
  String get usageWindowDayShort;

  /// Plan Usage: limit window measured in days.
  ///
  /// In en, this message translates to:
  /// **'{count, plural, one {{count} Day} other {{count} Days}}'**
  String usageWindowDays(int count);

  /// Plan Usage: five-hour limit window.
  ///
  /// In en, this message translates to:
  /// **'5 Hours'**
  String get usageWindowFiveHours;

  /// Plan Usage: limit window measured in hours.
  ///
  /// In en, this message translates to:
  /// **'{count, plural, one {{count} Hour} other {{count} Hours}}'**
  String usageWindowHours(int count);

  /// Plan Usage: monthly limit window.
  ///
  /// In en, this message translates to:
  /// **'Monthly'**
  String get usageWindowMonth;

  /// Plan Usage card: short name of the monthly window.
  ///
  /// In en, this message translates to:
  /// **'mo'**
  String get usageWindowMonthShort;

  /// Plan Usage: limit window of unknown length.
  ///
  /// In en, this message translates to:
  /// **'Current Period'**
  String get usageWindowPeriod;

  /// Plan Usage: weekly limit window.
  ///
  /// In en, this message translates to:
  /// **'Weekly'**
  String get usageWindowWeek;

  /// Plan Usage card: short name of the weekly window.
  ///
  /// In en, this message translates to:
  /// **'wk'**
  String get usageWindowWeekShort;

  /// Name of the workspace that is the project folder itself.
  ///
  /// In en, this message translates to:
  /// **'Main Workspace'**
  String get workspaceMain;

  /// Workspace page: segment for Git changes.
  ///
  /// In en, this message translates to:
  /// **'Changes'**
  String get workspaceTabChanges;

  /// Workspace page: segment for the file browser.
  ///
  /// In en, this message translates to:
  /// **'Files'**
  String get workspaceTabFiles;

  /// Workspace page: segment for session history.
  ///
  /// In en, this message translates to:
  /// **'History'**
  String get workspaceTabHistory;

  /// Mobile bots list title and toolbar button tooltip.
  ///
  /// In en, this message translates to:
  /// **'Bots'**
  String get discTitle;

  /// Mobile bots: archive the current 1:1 bot chat and start fresh.
  ///
  /// In en, this message translates to:
  /// **'Reset this chat'**
  String get botNewChat;

  /// Confirmation message when starting a new bot chat while a round is still active.
  ///
  /// In en, this message translates to:
  /// **'A reply is still in progress. Starting a new chat will stop this round and archive the current history while keeping SOUL and memory. Continue?'**
  String get botNewChatActiveConfirm;

  /// Action in discussion details to clear agent context and start a fresh session without archiving.
  ///
  /// In en, this message translates to:
  /// **'Restart Session'**
  String get discRestartSession;

  /// Subtitle explaining that restarting the session clears context while keeping chat history.
  ///
  /// In en, this message translates to:
  /// **'Clear context, keep chat history'**
  String get discRestartSessionSubtitle;

  /// Confirmation dialog body when restarting a busy discussion session on mobile.
  ///
  /// In en, this message translates to:
  /// **'Active or queued requests will be stopped and agent context cleared without archiving the chat. Continue?'**
  String get discRestartSessionActiveConfirm;

  /// Snackbar text shown after restarting a discussion session on mobile.
  ///
  /// In en, this message translates to:
  /// **'Session restarted; next message starts with fresh context'**
  String get discRestartSessionDone;

  /// Mobile bots: badge indicating Feishu DM sync.
  ///
  /// In en, this message translates to:
  /// **'Feishu DM'**
  String get botLarkDm;

  /// Mobile bots: badge indicating a Feishu group route.
  ///
  /// In en, this message translates to:
  /// **'Feishu Group'**
  String get botLarkGroup;

  /// Mobile discussions: Name
  ///
  /// In en, this message translates to:
  /// **'Name'**
  String get discName;

  /// Mobile discussions: Description
  ///
  /// In en, this message translates to:
  /// **'Description'**
  String get discDescription;

  /// Mobile discussions: Workspace on this computer
  ///
  /// In en, this message translates to:
  /// **'Workspace on this computer'**
  String get discWorkspace;

  /// Mobile discussions: Save
  ///
  /// In en, this message translates to:
  /// **'Save'**
  String get discSave;

  /// Mobile discussions: Cancel
  ///
  /// In en, this message translates to:
  /// **'Cancel'**
  String get discCancel;

  /// Mobile discussions: Retry
  ///
  /// In en, this message translates to:
  /// **'Retry'**
  String get discRetry;

  /// Mobile discussions: Close
  ///
  /// In en, this message translates to:
  /// **'Close'**
  String get discClose;

  /// Mobile discussions: Search messages
  ///
  /// In en, this message translates to:
  /// **'Search messages'**
  String get discSearch;

  /// Mobile discussions: Discussion details
  ///
  /// In en, this message translates to:
  /// **'Chat details'**
  String get discDetails;

  /// Mobile discussions: Agents
  ///
  /// In en, this message translates to:
  /// **'Agents'**
  String get discMembers;

  /// Mobile discussions: Agent
  ///
  /// In en, this message translates to:
  /// **'Agent'**
  String get discAgent;

  /// Mobile discussions: Base branch (optional)
  ///
  /// In en, this message translates to:
  /// **'Base branch (optional)'**
  String get discBase;

  /// Mobile discussions: Restart worker with these settings
  ///
  /// In en, this message translates to:
  /// **'Restart worker with these settings'**
  String get discApplyNow;

  /// Mobile discussions: Restart and continue
  ///
  /// In en, this message translates to:
  /// **'Restart and continue'**
  String get discRestart;

  /// Mobile discussions: Continue queued requests
  ///
  /// In en, this message translates to:
  /// **'Continue queued requests'**
  String get discResume;

  /// Mobile discussions: Key messages
  ///
  /// In en, this message translates to:
  /// **'Key messages'**
  String get discKey;

  /// Mobile discussions: Mark as key
  ///
  /// In en, this message translates to:
  /// **'Mark as key'**
  String get discMarkKey;

  /// Mobile discussions: Unmark as key
  ///
  /// In en, this message translates to:
  /// **'Unmark as key'**
  String get discUnmarkKey;

  /// Mobile discussions: Quote
  ///
  /// In en, this message translates to:
  /// **'Quote'**
  String get discQuote;

  /// Mobile discussions: Answer
  ///
  /// In en, this message translates to:
  /// **'Answer'**
  String get discAnswer;

  /// Mobile discussions: submit button for a multi-select question
  ///
  /// In en, this message translates to:
  /// **'Submit'**
  String get discSubmitAnswer;

  /// Mobile discussions: button that opens an optional note dialog for a multi-select question
  ///
  /// In en, this message translates to:
  /// **'Add note…'**
  String get discMultiAddNote;

  /// Mobile discussions: hint inside the optional note dialog for a multi-select question
  ///
  /// In en, this message translates to:
  /// **'Optional note or another answer…'**
  String get discMultiNoteHint;

  /// Mobile discussions: Send
  ///
  /// In en, this message translates to:
  /// **'Send'**
  String get discSend;

  /// Mobile discussions: Message the discussion…
  ///
  /// In en, this message translates to:
  /// **'Send a message…'**
  String get discMessageHint;

  /// Mobile discussions: Load newer messages
  ///
  /// In en, this message translates to:
  /// **'Load newer messages'**
  String get discLater;

  /// Mobile discussions: Jump to latest
  ///
  /// In en, this message translates to:
  /// **'Jump to latest'**
  String get discLatest;

  /// Mobile discussions: This discussion is archived
  ///
  /// In en, this message translates to:
  /// **'This chat is archived'**
  String get discReadOnly;

  /// Mobile discussions: Disconnected. Your draft is kept.
  ///
  /// In en, this message translates to:
  /// **'Disconnected. Your draft is kept.'**
  String get discOffline;

  /// Mobile discussions: Edit discussion
  ///
  /// In en, this message translates to:
  /// **'Edit chat'**
  String get discRename;

  /// Mobile discussions: Archive
  ///
  /// In en, this message translates to:
  /// **'Archive'**
  String get discArchive;

  /// Mobile discussions: Restore
  ///
  /// In en, this message translates to:
  /// **'Restore'**
  String get discRestore;

  /// Mobile discussions: Stop execution
  ///
  /// In en, this message translates to:
  /// **'Stop execution'**
  String get discStop;

  /// Mobile discussions: Run in the same directory
  ///
  /// In en, this message translates to:
  /// **'Run in the same directory'**
  String get discConfirm;

  /// Mobile discussions: Use an independent worktree
  ///
  /// In en, this message translates to:
  /// **'Use an independent worktree'**
  String get discIsolate;

  /// Mobile discussions: Another agent may be changing files in this directory. Continue only after checking for conflicts.
  ///
  /// In en, this message translates to:
  /// **'Another agent may be changing files in this directory. Continue only after checking for conflicts.'**
  String get discConcurrentWarning;

  /// Mobile discussions: Open worker terminal
  ///
  /// In en, this message translates to:
  /// **'Open worker terminal'**
  String get discOpenWorker;

  /// Mobile discussions: Add a file
  ///
  /// In en, this message translates to:
  /// **'Add a file'**
  String get discAddFile;

  /// Mobile discussions: Add a photo
  ///
  /// In en, this message translates to:
  /// **'Add a photo'**
  String get discAddPhoto;

  /// Mobile discussions: Each attachment must be 20 MiB or smaller
  ///
  /// In en, this message translates to:
  /// **'Each attachment must be 20 MiB or smaller'**
  String get discFileLarge;

  /// Mobile discussions: Up to 10 attachments per message
  ///
  /// In en, this message translates to:
  /// **'Up to 10 attachments per message'**
  String get discFileLimit;

  /// Mobile discussions: The attachment download was incomplete
  ///
  /// In en, this message translates to:
  /// **'The attachment download was incomplete'**
  String get discDownloadError;

  /// Mobile discussions: The result is not confirmed. Retry the same request to avoid duplicates.
  ///
  /// In en, this message translates to:
  /// **'The result is not confirmed. Retry the same request to avoid duplicates.'**
  String get discUnknown;

  /// Mobile discussions: Edit as a new message
  ///
  /// In en, this message translates to:
  /// **'Edit as a new message'**
  String get discEditDraft;

  /// Mobile discussions: The previous message may already have been sent. Check the discussion before sending a new message.
  ///
  /// In en, this message translates to:
  /// **'The previous message may already have been sent. Check the chat before sending a new message.'**
  String get discEditDraftWarning;

  /// Mobile discussions: No messages yet
  ///
  /// In en, this message translates to:
  /// **'No messages yet'**
  String get discNoMessages;

  /// Mobile discussions: Needs your answer
  ///
  /// In en, this message translates to:
  /// **'Needs your answer'**
  String get discWaiting;

  /// Mobile discussions: Queued
  ///
  /// In en, this message translates to:
  /// **'Queued'**
  String get discStateQueued;

  /// Mobile discussions: Needs confirmation
  ///
  /// In en, this message translates to:
  /// **'Needs confirmation'**
  String get discStateHeld;

  /// Mobile discussions: Blocked
  ///
  /// In en, this message translates to:
  /// **'Blocked'**
  String get discStateBlocked;

  /// Mobile discussions: Starting
  ///
  /// In en, this message translates to:
  /// **'Starting'**
  String get discStateStarting;

  /// Mobile discussions: Running
  ///
  /// In en, this message translates to:
  /// **'Running'**
  String get discStateRunning;

  /// Mobile discussions: Waiting for an answer
  ///
  /// In en, this message translates to:
  /// **'Waiting for an answer'**
  String get discStateWaiting;

  /// Mobile discussions: Done
  ///
  /// In en, this message translates to:
  /// **'Done'**
  String get discStateDone;

  /// Mobile discussions: Failed
  ///
  /// In en, this message translates to:
  /// **'Failed'**
  String get discStateFailed;

  /// Mobile discussions: Interrupted
  ///
  /// In en, this message translates to:
  /// **'Interrupted'**
  String get discStateInterrupted;

  /// Mobile discussions: Stopped
  ///
  /// In en, this message translates to:
  /// **'Stopped'**
  String get discStateStopped;

  /// Mobile discussions: Cancelled
  ///
  /// In en, this message translates to:
  /// **'Cancelled'**
  String get discStateCancelled;

  /// Mobile discussions: Select the attachment again to retry this message. Its request ID will be kept.
  ///
  /// In en, this message translates to:
  /// **'Select the attachment again to retry this message.'**
  String get discDraftFilesExpired;

  /// Open the report attached to a discussion reply
  ///
  /// In en, this message translates to:
  /// **'Read report'**
  String get discReport;

  /// Discard an uncertain member form and explicitly start a new request
  ///
  /// In en, this message translates to:
  /// **'Start a new request'**
  String get discNewRequest;

  /// Confirmation before replacing an uncertain member request
  ///
  /// In en, this message translates to:
  /// **'The previous request may already have added an agent or created a worktree. Check its result before starting again.'**
  String get discNewRequestWarning;

  /// Mobile discussions: copy a message's text
  ///
  /// In en, this message translates to:
  /// **'Copy'**
  String get discCopy;

  /// Profile screen title and the settings section title: the user's name and avatar.
  ///
  /// In en, this message translates to:
  /// **'Name and Avatar'**
  String get profileTitle;

  /// Profile screen: note that the profile belongs to the currently connected computer.
  ///
  /// In en, this message translates to:
  /// **'Used in all chats on {computer}.'**
  String profileNote(String computer);

  /// Settings: subtitle of the profile row.
  ///
  /// In en, this message translates to:
  /// **'Profile on {computer}'**
  String profileRowNote(String computer);

  /// Profile screen: label of the name field.
  ///
  /// In en, this message translates to:
  /// **'Name'**
  String get profileName;

  /// Profile screen: the name is empty or longer than 60 characters.
  ///
  /// In en, this message translates to:
  /// **'Name must be 1–60 characters'**
  String get profileNameInvalid;

  /// Profile screen: pick an avatar from the photo library.
  ///
  /// In en, this message translates to:
  /// **'Choose Image'**
  String get profileChoose;

  /// Profile screen: remove the avatar (falls back to the first letter of the name).
  ///
  /// In en, this message translates to:
  /// **'Remove Avatar'**
  String get profileRemove;

  /// Profile screen: save the name and avatar.
  ///
  /// In en, this message translates to:
  /// **'Save'**
  String get profileSave;

  /// Profile screen: the picked image is too large to send to the computer.
  ///
  /// In en, this message translates to:
  /// **'This image is too large. Choose a smaller one.'**
  String get profileImageTooLarge;

  /// Mobile discussions: title of the page that edits one of your agent members
  ///
  /// In en, this message translates to:
  /// **'Edit Agent'**
  String get discEditMember;

  /// Mobile discussions: shown in the agent picker when the computer reports no agents
  ///
  /// In en, this message translates to:
  /// **'No agents on this computer'**
  String get discNoAgents;

  /// Mobile discussions: label of the agent member's model field
  ///
  /// In en, this message translates to:
  /// **'Model'**
  String get discModelLabel;

  /// Mobile discussions: label of the agent member's reasoning effort field
  ///
  /// In en, this message translates to:
  /// **'Reasoning effort'**
  String get discEffortLabel;

  /// Mobile discussions: placeholder of the model and reasoning effort fields; empty means the agent's default
  ///
  /// In en, this message translates to:
  /// **'Default'**
  String get discDefault;

  /// Mobile discussions: label of where the agent member works
  ///
  /// In en, this message translates to:
  /// **'Working directory'**
  String get discWorkDir;

  /// Mobile discussions: segment, the agent works in an existing workspace
  ///
  /// In en, this message translates to:
  /// **'Existing workspace'**
  String get discExistingWorkspace;

  /// Mobile discussions: segment, create a new git worktree for the agent
  ///
  /// In en, this message translates to:
  /// **'New worktree'**
  String get discNewWorktreeMode;

  /// Mobile discussions: search found nothing
  ///
  /// In en, this message translates to:
  /// **'No matching messages'**
  String get discNoHits;

  /// Mobile discussions: input placeholder while answering an agent's question
  ///
  /// In en, this message translates to:
  /// **'Your answer…'**
  String get discAnswerHint;

  /// Mobile discussions: chip in the input while answering the question an agent asked
  ///
  /// In en, this message translates to:
  /// **'Answer {name}'**
  String discAnswerTo(String name);

  /// Mobile discussions: label of the new worktree's name on the agent member page
  ///
  /// In en, this message translates to:
  /// **'Worktree name'**
  String get discWorktreeName;

  /// Mobile discussions: details section showing the summary an agent wrote
  ///
  /// In en, this message translates to:
  /// **'Summary'**
  String get discSummary;

  /// Mobile discussions: details action asking an agent to write the discussion summary
  ///
  /// In en, this message translates to:
  /// **'Update summary'**
  String get discSummarize;

  /// Mobile discussions: details action and confirm button removing the summary
  ///
  /// In en, this message translates to:
  /// **'Clear summary'**
  String get discSummaryClear;

  /// Mobile discussions: text of the request posted to an agent when the user taps Update summary
  ///
  /// In en, this message translates to:
  /// **'Summarize this chat so far and save it as the chat summary: decisions, open questions, and who is doing what.'**
  String get discSummarizeRequest;

  /// Mobile discussions: state of a request handled in the round of the request sent just before it
  ///
  /// In en, this message translates to:
  /// **'Merged into the previous request'**
  String get discStateMerged;

  /// Mobile discussions: composer placeholder when addressing one agent member
  ///
  /// In en, this message translates to:
  /// **'Request for {name}'**
  String discMessageHintTo(String name);

  /// Mobile discussions: toggle button to expand or collapse tool activity on a running execution
  ///
  /// In en, this message translates to:
  /// **'Activity'**
  String get discTrace;

  /// Mobile discussions: toggle button showing how many tool calls an execution recorded
  ///
  /// In en, this message translates to:
  /// **'Activity ({count})'**
  String discTraceCount(int count);

  /// Mobile discussions: placeholder while fetching an execution's activity trace
  ///
  /// In en, this message translates to:
  /// **'Loading activity…'**
  String get discTraceLoading;

  /// Mobile discussions: shown when an expanded execution has no recorded tool calls yet
  ///
  /// In en, this message translates to:
  /// **'No tool calls recorded in this round'**
  String get discTraceEmpty;

  /// Mobile discussions: badge showing how many background subagents are running for an execution
  ///
  /// In en, this message translates to:
  /// **'{count, plural, one {1 subagent} other {{count} subagents}}'**
  String discSubagents(int count);

  /// Context token usage when the model window is unknown.
  ///
  /// In en, this message translates to:
  /// **'{used} tokens'**
  String chatContextTokens(int used);

  /// Tooltip for the microphone button that starts voice-to-draft recording.
  ///
  /// In en, this message translates to:
  /// **'Voice input'**
  String get voiceButtonTooltip;

  /// Tooltip for cancelling an active voice recording or transcription.
  ///
  /// In en, this message translates to:
  /// **'Cancel recording'**
  String get voiceCancelTooltip;

  /// Tooltip for finishing voice recording and starting transcription.
  ///
  /// In en, this message translates to:
  /// **'Finish and transcribe'**
  String get voiceFinishTooltip;

  /// Status text shown while speech audio is being transcribed.
  ///
  /// In en, this message translates to:
  /// **'Transcribing…'**
  String get voiceTranscribing;

  /// Status text shown inline inside the input field while listening for voice input.
  ///
  /// In en, this message translates to:
  /// **'Listening…'**
  String get voiceListening;

  /// Hint shown inline inside the input field while holding to record voice.
  ///
  /// In en, this message translates to:
  /// **'Slide up to cancel'**
  String get voiceSlideUpToCancel;

  /// Hint shown inline inside the input field when finger slides up into the cancel zone during hold-to-talk.
  ///
  /// In en, this message translates to:
  /// **'Release to cancel'**
  String get voiceReleaseToCancel;

  /// Button label to retry transcribing a saved voice recording after failure.
  ///
  /// In en, this message translates to:
  /// **'Retry'**
  String get voiceRetry;

  /// Tooltip to discard a failed voice recording.
  ///
  /// In en, this message translates to:
  /// **'Discard'**
  String get voiceDiscard;

  /// Notice shown when a voice recording hits its maximum duration and auto-finishes.
  ///
  /// In en, this message translates to:
  /// **'Reached time limit; transcribing recorded audio'**
  String get voiceLimitReached;

  /// Notice shown when recording was interrupted by a call or backgrounding, keeping the audio file for retry.
  ///
  /// In en, this message translates to:
  /// **'Recording paused; tap Retry to transcribe'**
  String get voiceInterruptedSaved;

  /// Dialog title when microphone or speech recognition permission is denied.
  ///
  /// In en, this message translates to:
  /// **'Microphone Permission Needed'**
  String get voicePermissionTitle;

  /// Dialog body explaining why microphone permission is needed.
  ///
  /// In en, this message translates to:
  /// **'Allow microphone access in System Settings to record voice drafts.'**
  String get voicePermissionBody;

  /// Dialog body when on-device speech recognition permission is denied.
  ///
  /// In en, this message translates to:
  /// **'Allow microphone and speech recognition access in System Settings, or switch to a cloud engine in Voice Settings.'**
  String get voiceSpeechPermissionBody;

  /// Confirm button to open system settings for voice permissions.
  ///
  /// In en, this message translates to:
  /// **'Open Settings'**
  String get voiceOpenSettings;

  /// Action button to open Posse voice settings.
  ///
  /// In en, this message translates to:
  /// **'Voice Settings'**
  String get voiceConfigureCloud;

  /// Error shown when a cloud voice engine has no saved API key.
  ///
  /// In en, this message translates to:
  /// **'API key not set for the selected voice engine'**
  String get voiceErrorMissingKey;

  /// Error shown when the configured voice API endpoint URL is invalid.
  ///
  /// In en, this message translates to:
  /// **'Invalid voice API URL'**
  String get voiceErrorInvalidUrl;

  /// Error shown when the cloud ASR endpoint returns 401 or 403.
  ///
  /// In en, this message translates to:
  /// **'Voice API key rejected'**
  String get voiceErrorAuth;

  /// Error shown when the cloud ASR endpoint returns 429.
  ///
  /// In en, this message translates to:
  /// **'Voice API rate limit reached'**
  String get voiceErrorRateLimit;

  /// Error shown when a network failure interrupts cloud transcription.
  ///
  /// In en, this message translates to:
  /// **'Network error while transcribing'**
  String get voiceErrorNetwork;

  /// Error shown when cloud transcription times out.
  ///
  /// In en, this message translates to:
  /// **'Transcription timed out'**
  String get voiceErrorTimeout;

  /// Error shown when transcription succeeds with empty text.
  ///
  /// In en, this message translates to:
  /// **'No speech recognized'**
  String get voiceErrorEmpty;

  /// Error shown when native speech recognition is unavailable.
  ///
  /// In en, this message translates to:
  /// **'System speech recognition is unavailable on this device'**
  String get voiceErrorUnavailable;

  /// Generic fallback error when voice recording or transcription fails.
  ///
  /// In en, this message translates to:
  /// **'Transcription failed'**
  String get voiceErrorFailed;

  /// Settings section and page title for voice-to-draft input.
  ///
  /// In en, this message translates to:
  /// **'Voice Input'**
  String get voiceSettingsTitle;

  /// Voice settings: section title for choosing the speech recognition engine.
  ///
  /// In en, this message translates to:
  /// **'Recognition Engine'**
  String get voiceEngineSection;

  /// Voice engine option: iOS/Android built-in speech recognizer.
  ///
  /// In en, this message translates to:
  /// **'System On-Device'**
  String get voiceEngineNative;

  /// Voice engine option: OpenAI transcription API.
  ///
  /// In en, this message translates to:
  /// **'OpenAI'**
  String get voiceEngineOpenAI;

  /// Voice engine option: Groq hosted Whisper API.
  ///
  /// In en, this message translates to:
  /// **'Groq Whisper'**
  String get voiceEngineGroq;

  /// Voice engine option: SiliconFlow OpenAI-compatible ASR API.
  ///
  /// In en, this message translates to:
  /// **'SiliconFlow'**
  String get voiceEngineSiliconFlow;

  /// Voice engine option: Volcengine Doubao Flash ASR HTTP API.
  ///
  /// In en, this message translates to:
  /// **'Volcengine Doubao'**
  String get voiceEngineVolcengine;

  /// Voice engine option: custom OpenAI-compatible /audio/transcriptions endpoint.
  ///
  /// In en, this message translates to:
  /// **'Custom (OpenAI-Compatible)'**
  String get voiceEngineCustom;

  /// Short summary on Settings main page when using system native recognition.
  ///
  /// In en, this message translates to:
  /// **'System on-device'**
  String get voiceSummaryNative;

  /// Short summary on Settings main page when a cloud voice engine has an API key saved.
  ///
  /// In en, this message translates to:
  /// **'{engine} · Key saved'**
  String voiceSummaryCloudReady(String engine);

  /// Short summary on Settings main page when a cloud voice engine has no API key.
  ///
  /// In en, this message translates to:
  /// **'{engine} · API key needed'**
  String voiceSummaryCloudMissing(String engine);

  /// Privacy and storage note for cloud BYOK voice recognition.
  ///
  /// In en, this message translates to:
  /// **'Transcribes directly via provider. Audio is deleted after; API key stays in keychain.'**
  String get voiceCloudNote;

  /// Voice settings: section title for cloud API key, URL, and model.
  ///
  /// In en, this message translates to:
  /// **'API Configuration'**
  String get voiceCredentialsSection;

  /// Label for the cloud ASR API key field.
  ///
  /// In en, this message translates to:
  /// **'API Key'**
  String get voiceApiKeyLabel;

  /// Placeholder in the API key field when a key is already stored.
  ///
  /// In en, this message translates to:
  /// **'Enter a new key to replace'**
  String get voiceApiKeySavedHint;

  /// Placeholder in the API key field when no key is stored.
  ///
  /// In en, this message translates to:
  /// **'Paste your API key'**
  String get voiceApiKeyEmptyHint;

  /// Button to save the entered API key.
  ///
  /// In en, this message translates to:
  /// **'Save Key'**
  String get voiceApiKeySave;

  /// Button to remove the saved API key.
  ///
  /// In en, this message translates to:
  /// **'Clear'**
  String get voiceApiKeyClear;

  /// Feedback notice after saving an API key.
  ///
  /// In en, this message translates to:
  /// **'API key saved'**
  String get voiceApiKeySaved;

  /// Feedback notice after clearing an API key.
  ///
  /// In en, this message translates to:
  /// **'API key cleared'**
  String get voiceApiKeyCleared;

  /// Label for the optional custom API endpoint URL.
  ///
  /// In en, this message translates to:
  /// **'Endpoint URL'**
  String get voiceBaseUrlLabel;

  /// Label for the ASR model or resource ID field.
  ///
  /// In en, this message translates to:
  /// **'Model'**
  String get voiceModelLabel;

  /// Voice settings: section title for recognition language preference.
  ///
  /// In en, this message translates to:
  /// **'Language'**
  String get voiceLanguageSection;

  /// Voice language option: automatic detection.
  ///
  /// In en, this message translates to:
  /// **'Auto'**
  String get voiceLanguageAuto;

  /// Voice language option: Chinese.
  ///
  /// In en, this message translates to:
  /// **'Chinese'**
  String get voiceLanguageZh;

  /// Voice language option: English.
  ///
  /// In en, this message translates to:
  /// **'English'**
  String get voiceLanguageEn;

  /// Voice settings: section title for custom technical terms.
  ///
  /// In en, this message translates to:
  /// **'Coding Vocabulary Hints'**
  String get voiceVocabSection;

  /// Placeholder for the custom coding vocabulary hints text field.
  ///
  /// In en, this message translates to:
  /// **'Posse, worktree, rebase, Tailscale, QUIC…'**
  String get voiceVocabHint;

  /// Explanation below the custom vocabulary text field.
  ///
  /// In en, this message translates to:
  /// **'Comma-separated; combined with project and branch names.'**
  String get voiceVocabNote;

  /// Terminal settings toggle: keep the editable voice and staged draft input bar pinned above the key bar by default.
  ///
  /// In en, this message translates to:
  /// **'Persistent Voice & Draft Bar'**
  String get settingsTerminalDraftDefault;

  /// Terminal settings toggle: keep the shortcut key bar expanded below the persistent draft input bar by default.
  ///
  /// In en, this message translates to:
  /// **'Show Shortcut Key Bar by Default'**
  String get settingsTerminalKeyBarDefault;

  /// Label in key bar settings for the built-in staged draft and voice input button.
  ///
  /// In en, this message translates to:
  /// **'Draft / Voice'**
  String get terminalKeyVoice;

  /// Placeholder inside the terminal staged draft input bar.
  ///
  /// In en, this message translates to:
  /// **'Type or dictate a draft…'**
  String get terminalDraftHint;

  /// Tooltip for inserting the staged draft into the terminal without pressing Enter.
  ///
  /// In en, this message translates to:
  /// **'Paste without Enter'**
  String get terminalDraftPaste;

  /// Tooltip for sending the staged draft to the terminal with Enter.
  ///
  /// In en, this message translates to:
  /// **'Send to terminal'**
  String get terminalDraftSend;

  /// Tooltip for collapsing the terminal staged draft input bar while keeping unsent text.
  ///
  /// In en, this message translates to:
  /// **'Hide draft bar'**
  String get terminalDraftHide;

  /// Notice shown when Paste without Enter is blocked because the terminal does not have bracketed paste enabled or the text contains unsafe control sequences.
  ///
  /// In en, this message translates to:
  /// **'Paste without Enter supports single-line plain text only; use Send for multi-line or control characters'**
  String get terminalDraftPasteUnsafe;

  /// Error shown when persisting the voice API key to keychain or keystore fails.
  ///
  /// In en, this message translates to:
  /// **'Failed to save API key'**
  String get voiceApiKeySaveFailed;

  /// Error shown when deleting the voice API key from keychain or keystore fails.
  ///
  /// In en, this message translates to:
  /// **'Failed to clear API key'**
  String get voiceApiKeyClearFailed;

  /// Validation hint under the voice endpoint URL field when a non-HTTPS URL is entered while insecure HTTP is disabled.
  ///
  /// In en, this message translates to:
  /// **'Use an https:// URL, or enable insecure HTTP below for local network servers'**
  String get voiceHttpsRequired;

  /// Voice settings toggle allowing plain http:// endpoints for self-hosted local network servers.
  ///
  /// In en, this message translates to:
  /// **'Allow Insecure HTTP (LAN Only)'**
  String get voiceAllowInsecureHttp;

  /// Warning note below the insecure HTTP toggle in voice settings.
  ///
  /// In en, this message translates to:
  /// **'Sends audio and API key unencrypted. Trusted LAN only.'**
  String get voiceAllowInsecureHttpNote;

  /// Status next to the API key field and under a cloud engine in the engine list when its API key is stored in the keychain.
  ///
  /// In en, this message translates to:
  /// **'Key saved'**
  String get voiceKeyStateSaved;

  /// Status next to the API key field and under the selected cloud engine when no API key is stored yet.
  ///
  /// In en, this message translates to:
  /// **'API key needed'**
  String get voiceKeyStateMissing;

  /// Collapsible row in voice settings that holds the endpoint URL, model and insecure HTTP options.
  ///
  /// In en, this message translates to:
  /// **'Advanced'**
  String get voiceAdvancedSection;

  /// Hint under the endpoint URL field when the custom OpenAI-compatible engine is selected and no URL has been entered.
  ///
  /// In en, this message translates to:
  /// **'The custom engine needs an endpoint URL'**
  String get voiceCustomUrlRequired;

  /// Accessibility label of the terminal key bar Draft / Voice key when the draft bar is collapsed with unsent text or a recording waiting for retry.
  ///
  /// In en, this message translates to:
  /// **'Draft / Voice, unsent draft'**
  String get terminalKeyVoiceHasDraft;

  /// Computer switcher section header listing unpaired SSH remote hosts configured on the connected host Mac.
  ///
  /// In en, this message translates to:
  /// **'SSH Remote Hosts on {host}'**
  String remoteHostsSectionTitle(String host);

  /// Placeholder row shown while fetching the host Mac's SSH remote host list.
  ///
  /// In en, this message translates to:
  /// **'Loading remote hosts…'**
  String get remoteHostsLoading;

  /// Action button in the SSH remote hosts section header to manually refresh the list from the connected host Mac.
  ///
  /// In en, this message translates to:
  /// **'Sync'**
  String get remoteHostsSync;

  /// Trailing status label on an SSH remote host row that is already paired on this phone.
  ///
  /// In en, this message translates to:
  /// **'Paired'**
  String get remoteHostPaired;

  /// Long-press action on a saved remote computer to re-fetch fresh pairing and QUIC credentials via the connected host Mac.
  ///
  /// In en, this message translates to:
  /// **'Refresh connection via {host}'**
  String remoteRefreshViaHost(String host);

  /// Title of the bottom sheet that pairs and connects to a remote SSH host via the host Mac.
  ///
  /// In en, this message translates to:
  /// **'Connect Remote Host'**
  String get remotePairTitle;

  /// Title of the bottom sheet when refreshing credentials for an already-saved remote SSH host.
  ///
  /// In en, this message translates to:
  /// **'Refresh Remote Connection'**
  String get remotePairRefreshTitle;

  /// Progress label while the host Mac is opening and authenticating the SSH connection.
  ///
  /// In en, this message translates to:
  /// **'Authenticating via SSH on host Mac…'**
  String get remotePairStageAuth;

  /// Progress label while probing whether Posse is installed and running on the remote host.
  ///
  /// In en, this message translates to:
  /// **'Checking remote Posse service…'**
  String get remotePairStageProbe;

  /// Progress label while starting the Posse daemon on the remote host.
  ///
  /// In en, this message translates to:
  /// **'Starting remote Posse daemon…'**
  String get remotePairStageStart;

  /// Progress label while forwarding the remote Unix socket and handshaking with the remote daemon.
  ///
  /// In en, this message translates to:
  /// **'Handshaking with remote Posse…'**
  String get remotePairStageHandshake;

  /// Progress label while the remote host issues a dedicated pairing ticket and QUIC/relay route.
  ///
  /// In en, this message translates to:
  /// **'Issuing direct connection credentials…'**
  String get remotePairStagePairing;

  /// Progress label while the phone establishes a direct connection to the remote host.
  ///
  /// In en, this message translates to:
  /// **'Connecting directly to remote host…'**
  String get remotePairStageConnecting;

  /// Progress label while re-attaching to the active pairing job after the phone switches transport.
  ///
  /// In en, this message translates to:
  /// **'Reconnecting to host Mac…'**
  String get remotePairStageReattaching;

  /// Header for a password or key passphrase prompt forwarded from the host Mac's SSH client.
  ///
  /// In en, this message translates to:
  /// **'SSH Authentication Required'**
  String get remotePairPromptSecretTitle;

  /// Placeholder text inside the obscured SSH password/passphrase field.
  ///
  /// In en, this message translates to:
  /// **'Enter password or passphrase'**
  String get remotePairPromptSecretHint;

  /// Header for a first-time SSH host fingerprint confirmation prompt.
  ///
  /// In en, this message translates to:
  /// **'Verify SSH Host Key'**
  String get remotePairPromptConfirmTitle;

  /// Confirm button to trust a new SSH host key fingerprint.
  ///
  /// In en, this message translates to:
  /// **'Trust & Continue'**
  String get remotePairPromptConfirmTrust;

  /// Header shown when SSH is waiting for hardware security key user presence on the host Mac.
  ///
  /// In en, this message translates to:
  /// **'Security Key Confirmation'**
  String get remotePairPromptNotifyTitle;

  /// Instruction under the hardware security key notification prompt.
  ///
  /// In en, this message translates to:
  /// **'Touch or confirm your security key on the host Mac to continue.'**
  String get remotePairPromptNotifyHint;

  /// Button to submit an SSH password or passphrase reply.
  ///
  /// In en, this message translates to:
  /// **'Submit'**
  String get remotePairSubmit;

  /// Button to cancel an in-progress remote host pairing job.
  ///
  /// In en, this message translates to:
  /// **'Cancel'**
  String get remotePairCancel;

  /// Button to retry remote host pairing or direct connection after a failure.
  ///
  /// In en, this message translates to:
  /// **'Retry'**
  String get remotePairRetry;

  /// Button to dismiss the remote pairing sheet.
  ///
  /// In en, this message translates to:
  /// **'Close'**
  String get remotePairClose;

  /// Diagnostic hint shown when direct connection fails and the remote host has neither Tailscale nor relay ready.
  ///
  /// In en, this message translates to:
  /// **'Direct connection failed. Neither Tailscale nor relay is ready on this remote host for off-LAN access.'**
  String get remotePairNoOffLanHint;

  /// Error shown when the phone loses connection to the host Mac and cannot re-attach to the pairing job.
  ///
  /// In en, this message translates to:
  /// **'Lost connection to the host Mac during pairing.'**
  String get remotePairErrorConnectionLost;

  /// Error shown when refreshing a saved remote host receives a mismatched public key.
  ///
  /// In en, this message translates to:
  /// **'The remote host returned a different identity key; refresh aborted to protect your saved host.'**
  String get remotePairErrorKeyMismatch;

  /// Error shown when refreshing a saved remote computer that was already removed.
  ///
  /// In en, this message translates to:
  /// **'The saved computer was removed; refresh aborted.'**
  String get remotePairErrorTargetMissing;

  /// Button to reject a single SSH host key or password prompt without closing the pairing sheet.
  ///
  /// In en, this message translates to:
  /// **'Reject'**
  String get remotePairReject;

  /// New Session: label for the agent model picker row.
  ///
  /// In en, this message translates to:
  /// **'Model'**
  String get sessionModel;

  /// New Session: default model or effort chip label.
  ///
  /// In en, this message translates to:
  /// **'Default'**
  String get sessionModelDefault;

  /// New Session: default model row label showing the agent's current default model.
  ///
  /// In en, this message translates to:
  /// **'Default ({model})'**
  String sessionModelDefaultWith(String model);

  /// New Session: title of the nested model picker bottom sheet.
  ///
  /// In en, this message translates to:
  /// **'Choose {agent} Model'**
  String sessionPickModel(String agent);

  /// New Session: search field placeholder in the model picker bottom sheet.
  ///
  /// In en, this message translates to:
  /// **'Search models or enter ID…'**
  String get sessionSearchModels;

  /// New Session: option to use a typed model ID not in the discovered list.
  ///
  /// In en, this message translates to:
  /// **'Use custom model “{model}”'**
  String sessionUseCustomModel(String model);

  /// New Session: inline error message when fetching agent models fails.
  ///
  /// In en, this message translates to:
  /// **'Couldn’t load models'**
  String get sessionLoadModelsError;

  /// New Session: section label above reasoning effort chips.
  ///
  /// In en, this message translates to:
  /// **'Effort'**
  String get sessionEffort;

  /// New Session: toggle chip label for fast mode.
  ///
  /// In en, this message translates to:
  /// **'Fast'**
  String get sessionFast;

  /// Effort chip label for none.
  ///
  /// In en, this message translates to:
  /// **'None'**
  String get sessionEffortNone;

  /// Effort chip label for minimal.
  ///
  /// In en, this message translates to:
  /// **'Min'**
  String get sessionEffortMinimal;

  /// Effort chip label for low.
  ///
  /// In en, this message translates to:
  /// **'Low'**
  String get sessionEffortLow;

  /// Effort chip label for medium.
  ///
  /// In en, this message translates to:
  /// **'Med'**
  String get sessionEffortMedium;

  /// Effort chip label for high.
  ///
  /// In en, this message translates to:
  /// **'High'**
  String get sessionEffortHigh;

  /// Effort chip label for extra high.
  ///
  /// In en, this message translates to:
  /// **'XHigh'**
  String get sessionEffortXHigh;

  /// Effort chip label for max.
  ///
  /// In en, this message translates to:
  /// **'Max'**
  String get sessionEffortMax;

  /// Effort chip label for ultra.
  ///
  /// In en, this message translates to:
  /// **'Ultra'**
  String get sessionEffortUltra;

  /// Pinned scratch workspace row at the top of the home projects list.
  ///
  /// In en, this message translates to:
  /// **'Drafts'**
  String get homeDrafts;

  /// Tooltip for starting a new session in the pinned Drafts workspace.
  ///
  /// In en, this message translates to:
  /// **'New Draft'**
  String get homeNewDraft;

  /// Description of the quick commands key in terminal shortcut key settings.
  ///
  /// In en, this message translates to:
  /// **'Quick commands (agent sessions)'**
  String get keysQuickCommands;

  /// Accessibility label for the slash key button that opens the quick commands sheet.
  ///
  /// In en, this message translates to:
  /// **'Quick commands'**
  String get quickCommandsOpenLabel;

  /// Segmented tab label for built-in slash commands in the quick commands sheet.
  ///
  /// In en, this message translates to:
  /// **'Commands'**
  String get quickCommandsTabCommands;

  /// Segmented tab label for skills in the quick commands sheet.
  ///
  /// In en, this message translates to:
  /// **'Skills'**
  String get quickCommandsTabSkills;

  /// Segmented tab label for reusable prompt snippets in the quick commands sheet.
  ///
  /// In en, this message translates to:
  /// **'Snippets'**
  String get quickCommandsTabSnippets;

  /// Dismissible inline tip below the segmented tabs explaining drag-to-reorder and default tab behavior.
  ///
  /// In en, this message translates to:
  /// **'Long-press tabs to reorder; first tab opens by default'**
  String get quickCommandsTabOrderHint;

  /// Live hint shown below the segmented tabs while dragging a tab to reorder. {tab} is the label of the tab currently in first position.
  ///
  /// In en, this message translates to:
  /// **'Release to save, default tab: {tab}'**
  String quickCommandsTabOrderLive(String tab);

  /// Accessibility label for the close button on the quick commands tab reorder tip.
  ///
  /// In en, this message translates to:
  /// **'Dismiss tip'**
  String get quickCommandsDismissHint;

  /// Empty state shown when no commands are available in the quick commands sheet.
  ///
  /// In en, this message translates to:
  /// **'No commands available'**
  String get quickCommandsEmptyCommands;

  /// Empty state shown when no skills are available in the quick commands sheet.
  ///
  /// In en, this message translates to:
  /// **'No skills available'**
  String get quickCommandsEmptySkills;

  /// Badge label for a skill bundled with the agent.
  ///
  /// In en, this message translates to:
  /// **'Built-in'**
  String get quickCommandsSkillBuiltin;

  /// Badge label for a skill discovered in the workspace or user directory.
  ///
  /// In en, this message translates to:
  /// **'Workspace'**
  String get quickCommandsSkillWorkspace;

  /// Button label to reset custom command or skill ordering back to defaults.
  ///
  /// In en, this message translates to:
  /// **'Reset'**
  String get quickCommandsResetOrder;

  /// Fallback description for /exit or /quit.
  ///
  /// In en, this message translates to:
  /// **'Exit the agent and return to the shell'**
  String get quickCmdExitDesc;

  /// Fallback description for /compact.
  ///
  /// In en, this message translates to:
  /// **'Compact the conversation to free context'**
  String get quickCmdCompactDesc;

  /// Fallback description for /clear.
  ///
  /// In en, this message translates to:
  /// **'Clear context and start a new session'**
  String get quickCmdClearDesc;

  /// Fallback description for /new.
  ///
  /// In en, this message translates to:
  /// **'End this conversation and start a new one'**
  String get quickCmdNewDesc;

  /// Fallback description for /model.
  ///
  /// In en, this message translates to:
  /// **'Switch models'**
  String get quickCmdModelDesc;

  /// Fallback description for /effort.
  ///
  /// In en, this message translates to:
  /// **'Adjust reasoning effort'**
  String get quickCmdEffortDesc;

  /// Fallback description for /plan.
  ///
  /// In en, this message translates to:
  /// **'Enter plan mode'**
  String get quickCmdPlanDesc;

  /// Fallback description for /resume.
  ///
  /// In en, this message translates to:
  /// **'Resume a previous session'**
  String get quickCmdResumeDesc;

  /// Fallback description for /diff.
  ///
  /// In en, this message translates to:
  /// **'View current changes'**
  String get quickCmdDiffDesc;

  /// Fallback description for /context.
  ///
  /// In en, this message translates to:
  /// **'View context usage'**
  String get quickCmdContextDesc;

  /// Fallback description for /usage.
  ///
  /// In en, this message translates to:
  /// **'View usage and quota'**
  String get quickCmdUsageDesc;

  /// Fallback description for /skills.
  ///
  /// In en, this message translates to:
  /// **'View available skills'**
  String get quickCmdSkillsDesc;

  /// Fallback description for /review.
  ///
  /// In en, this message translates to:
  /// **'Review current changes'**
  String get quickCmdReviewDesc;

  /// Fallback description for /tasks.
  ///
  /// In en, this message translates to:
  /// **'View background tasks'**
  String get quickCmdTasksDesc;

  /// Home list: compact badge on a collapsed parent session showing total linked sessions and how many are waiting.
  ///
  /// In en, this message translates to:
  /// **'{total} · {waiting} waiting'**
  String homeLinkedWaitingBadge(int total, int waiting);

  /// Home list: tooltip for expanding linked child sessions under a dispatcher.
  ///
  /// In en, this message translates to:
  /// **'Expand {count} linked sessions'**
  String homeLinkedExpandTip(int count);

  /// Home list: tooltip for collapsing linked child sessions under a dispatcher.
  ///
  /// In en, this message translates to:
  /// **'Collapse {count} linked sessions'**
  String homeLinkedCollapseTip(int count);

  /// Home list: subtle subtitle tag on a session dispatched from another project.
  ///
  /// In en, this message translates to:
  /// **'From {project}'**
  String homeLinkedFromProject(String project);

  /// Action to create a new parallel chat session under a bot.
  ///
  /// In en, this message translates to:
  /// **'New chat'**
  String get botsNewParallelChat;

  /// Display label for a bot's first default chat row under the bot tree.
  ///
  /// In en, this message translates to:
  /// **'Main chat'**
  String get botsMainChat;

  /// Display label for an untitled secondary parallel chat under a bot before its first message.
  ///
  /// In en, this message translates to:
  /// **'New chat'**
  String get botsUntitledChat;

  /// Action inside bot chat details to change the bound workspace.
  ///
  /// In en, this message translates to:
  /// **'Switch workspace'**
  String get botsSwitchWorkspace;

  /// Workspace picker option using the bot's configured default workspace.
  ///
  /// In en, this message translates to:
  /// **'Default ({name})'**
  String botsDefaultWorkspace(String name);

  /// Workspace picker option letting the daemon pick a workspace automatically.
  ///
  /// In en, this message translates to:
  /// **'Auto workspace'**
  String get botsAutoWorkspace;

  /// Confirmation snackbar after switching a bot chat workspace.
  ///
  /// In en, this message translates to:
  /// **'Workspace updated'**
  String get botsWorkspaceUpdated;

  /// Confirmation snackbar when switching a bot chat workspace during an active turn.
  ///
  /// In en, this message translates to:
  /// **'Workspace updated; takes effect on next turn'**
  String get botsWorkspacePending;

  /// Tooltip for the live agent terminal button in the discussion room AppBar.
  ///
  /// In en, this message translates to:
  /// **'Agent terminal'**
  String get botsOpenTerminal;

  /// Action label to open the built-in Winkfold avatar picker.
  ///
  /// In en, this message translates to:
  /// **'Built-in'**
  String get avatarPresetChoose;

  /// Action label to pick a random built-in Winkfold avatar.
  ///
  /// In en, this message translates to:
  /// **'Random avatar'**
  String get avatarPresetRandom;

  /// Title of the built-in Winkfold avatar picker sheet.
  ///
  /// In en, this message translates to:
  /// **'Choose Built-in Avatar'**
  String get avatarPresetTitle;

  /// Name of the Doodles built-in avatar pack.
  ///
  /// In en, this message translates to:
  /// **'Doodles'**
  String get avatarPackDoodles;

  /// Name of the Blocks built-in avatar pack.
  ///
  /// In en, this message translates to:
  /// **'Blocks'**
  String get avatarPackBlocks;

  /// Name of the Profiles built-in avatar pack.
  ///
  /// In en, this message translates to:
  /// **'Profiles'**
  String get avatarPackProfiles;

  /// Name of the Bloom built-in avatar pack.
  ///
  /// In en, this message translates to:
  /// **'Bloom'**
  String get avatarPackBloom;

  /// Name of the Stamps built-in avatar pack.
  ///
  /// In en, this message translates to:
  /// **'Stamps'**
  String get avatarPackStamps;

  /// Name of the Pixels built-in avatar pack.
  ///
  /// In en, this message translates to:
  /// **'Pixels'**
  String get avatarPackPixels;

  /// Discussion permission card: allow a specific permission rule for the rest of this session.
  ///
  /// In en, this message translates to:
  /// **'Allow session: {rule}'**
  String discPermAllowSessionRule(String rule);

  /// External card snapshot: link button to open the original message in the source platform.
  ///
  /// In en, this message translates to:
  /// **'Open original message'**
  String get discExtCardOpenOriginal;

  /// External card snapshot: read-only template identifier metadata.
  ///
  /// In en, this message translates to:
  /// **'Template: {id}'**
  String discExtCardTemplateRef(String id);

  /// External card snapshot: read-only card entity identifier metadata.
  ///
  /// In en, this message translates to:
  /// **'Card ID: {id}'**
  String discExtCardEntityRef(String id);

  /// Badge header on a third-party read-only Feishu card.
  ///
  /// In en, this message translates to:
  /// **'Feishu Card (Read-only)'**
  String get discExtCardBadge;

  /// Read-only hint pill for a stripped interactive callback button on a Feishu card.
  ///
  /// In en, this message translates to:
  /// **'{label} (Open in Feishu)'**
  String discExtCardDisabledHint(String label);

  /// Quick action on an external Feishu card to quote it for the bot.
  ///
  /// In en, this message translates to:
  /// **'Quote & inspect'**
  String get discExtCardQuoteInspect;

  /// Fallback title for an untitled collapsible panel inside a Feishu card.
  ///
  /// In en, this message translates to:
  /// **'Details'**
  String get discExtCardPanelDefault;

  /// Filter pill showing all turns in the discussion.
  ///
  /// In en, this message translates to:
  /// **'All ({count})'**
  String discFilterAll(int count);

  /// Filter pill showing turns needing approval, answer, or recovery.
  ///
  /// In en, this message translates to:
  /// **'Attention ({count})'**
  String discFilterAttention(int count);

  /// Filter pill showing turns containing starred key messages.
  ///
  /// In en, this message translates to:
  /// **'Key ({count})'**
  String discFilterStarred(int count);

  /// Empty state when turn filter matches zero items.
  ///
  /// In en, this message translates to:
  /// **'No turns match the current filter.'**
  String get discFilterEmpty;

  /// Compact turn index badge on a minimal turn divider.
  ///
  /// In en, this message translates to:
  /// **'#{num}'**
  String discTurnIndex(int num);

  /// Collapsed pill summarizing synced non-triggering Feishu group messages.
  ///
  /// In en, this message translates to:
  /// **'{count} synced Feishu messages'**
  String discChatterSynced(int count);

  /// Button to expand collapsed Feishu group chatter.
  ///
  /// In en, this message translates to:
  /// **'Expand'**
  String get discChatterExpand;

  /// Button to collapse expanded Feishu group chatter.
  ///
  /// In en, this message translates to:
  /// **'Collapse'**
  String get discChatterCollapse;

  /// Collapsed pill summarizing Feishu turns that ended with NO_REPLY.
  ///
  /// In en, this message translates to:
  /// **'{count} Feishu messages skipped silently'**
  String discSilentSkipped(int count);

  /// Status tag for a Feishu turn that ended silently with NO_REPLY.
  ///
  /// In en, this message translates to:
  /// **'Silent'**
  String get discTurnSilent;

  /// Toggle button in the Turns tab to reveal silent NO_REPLY turns.
  ///
  /// In en, this message translates to:
  /// **'Show silent ({count})'**
  String discTurnsShowSilent(int count);

  /// Toggle button in the Turns tab to hide silent NO_REPLY turns.
  ///
  /// In en, this message translates to:
  /// **'Hide silent'**
  String get discTurnsHideSilent;

  /// Toggle button to expand an earlier superseded draft rewritten by the style gate.
  ///
  /// In en, this message translates to:
  /// **'View pre-rewrite draft'**
  String get discGateRetryDraft;

  /// Toggle button to collapse an earlier superseded draft rewritten by the style gate.
  ///
  /// In en, this message translates to:
  /// **'Hide pre-rewrite draft'**
  String get discGateRetryDraftHide;

  /// Source tag on a message synced from a Feishu group.
  ///
  /// In en, this message translates to:
  /// **'Feishu group'**
  String get discLarkSource;

  /// Composer toggle state sending only to local Posse discussion.
  ///
  /// In en, this message translates to:
  /// **'Local only'**
  String get discLarkSendLocal;

  /// Composer toggle state that also posts to the linked Feishu group.
  ///
  /// In en, this message translates to:
  /// **'Send to Feishu group'**
  String get discLarkSendGroup;

  /// Bottom sheet tab for turn navigation and queue.
  ///
  /// In en, this message translates to:
  /// **'Turns'**
  String get discTabTurns;

  /// Bottom sheet tab for bot long-term memory, soul, and summary.
  ///
  /// In en, this message translates to:
  /// **'Memory'**
  String get discTabMemory;

  /// Bottom sheet tab for session environment and details.
  ///
  /// In en, this message translates to:
  /// **'Env'**
  String get discTabEnv;

  /// Bottom sheet tab for Feishu group sync settings.
  ///
  /// In en, this message translates to:
  /// **'Feishu'**
  String get discTabLark;

  /// Section title for turns in the current session.
  ///
  /// In en, this message translates to:
  /// **'Session Turns'**
  String get discTurnsTitle;

  /// Empty state in the Turns tab.
  ///
  /// In en, this message translates to:
  /// **'No turns yet'**
  String get discTurnsEmpty;

  /// Section title for the bot's cross-session MEMORY.md.
  ///
  /// In en, this message translates to:
  /// **'Long-Term Memory'**
  String get discMemoryTitle;

  /// Badge clarifying that MEMORY.md applies across all sessions.
  ///
  /// In en, this message translates to:
  /// **'Shared across chats'**
  String get discMemorySharedBadge;

  /// Displays how much of the prompt injection budget MEMORY.md uses.
  ///
  /// In en, this message translates to:
  /// **'Prompt budget {used} / {limit}'**
  String discMemoryBudget(String used, String limit);

  /// Input placeholder for appending one bullet to bot MEMORY.md.
  ///
  /// In en, this message translates to:
  /// **'Append a long-term memory note…'**
  String get discMemoryQuickPlaceholder;

  /// Empty state when bot MEMORY.md has no content.
  ///
  /// In en, this message translates to:
  /// **'No long-term memory yet'**
  String get discMemoryEmpty;

  /// Long-press message action to save a takeaway to bot long-term memory.
  ///
  /// In en, this message translates to:
  /// **'Save to memory'**
  String get discMemorySaveToBot;

  /// Short notice after saving a note to bot MEMORY.md.
  ///
  /// In en, this message translates to:
  /// **'Saved to bot memory'**
  String get discMemorySavedNotice;

  /// Section title for bot SOUL.md.
  ///
  /// In en, this message translates to:
  /// **'Bot Principles'**
  String get discSoulTitle;

  /// Empty state when bot SOUL.md is blank.
  ///
  /// In en, this message translates to:
  /// **'No SOUL.md principles yet'**
  String get discSoulEmpty;

  /// Badge clarifying that discussion summary is scoped only to this session.
  ///
  /// In en, this message translates to:
  /// **'This session only'**
  String get discSummaryShortBadge;

  /// Section title in the Feishu tab.
  ///
  /// In en, this message translates to:
  /// **'Group Sync Policy'**
  String get discLarkSyncTitle;

  /// Switch label to passively sync non-triggering Feishu group messages.
  ///
  /// In en, this message translates to:
  /// **'Sync regular group chatter'**
  String get discLarkSyncChatterLabel;

  /// Subtitle below the sync regular group chatter switch.
  ///
  /// In en, this message translates to:
  /// **'Non-triggering colleague messages are folded in as context without invoking the bot.'**
  String get discLarkSyncChatterHint;

  /// Explanation of outbound group messaging policy.
  ///
  /// In en, this message translates to:
  /// **'Follow-ups stay local by default. Toggle Send to Feishu group above the composer when you want to post to colleagues.'**
  String get discLarkSyncOutboundHint;

  /// Button to interrupt the current run and immediately start the first queued execution.
  ///
  /// In en, this message translates to:
  /// **'Run now'**
  String get discQueuePreempt;

  /// Button on the first queued execution in the message feed to stop the active previous turn and start this one immediately.
  ///
  /// In en, this message translates to:
  /// **'Interrupt previous & run'**
  String get discInterruptPrev;

  /// Compact pill showing queued execution count above the composer.
  ///
  /// In en, this message translates to:
  /// **'{count} queued'**
  String discQueueManage(int count);

  /// Badge for a passing test command in execution deliverables.
  ///
  /// In en, this message translates to:
  /// **'Passed'**
  String get discTestPassed;

  /// Badge for a failing test command in execution deliverables.
  ///
  /// In en, this message translates to:
  /// **'Failed'**
  String get discTestFailed;

  /// Echo label for a permission allowed once.
  ///
  /// In en, this message translates to:
  /// **'Allowed'**
  String get discPermResolvedAllow;

  /// Echo label for a permission allowed for the whole session.
  ///
  /// In en, this message translates to:
  /// **'Allowed for session'**
  String get discPermResolvedAllowSession;

  /// Echo label for a denied permission.
  ///
  /// In en, this message translates to:
  /// **'Denied'**
  String get discPermResolvedDeny;

  /// Decision source tag for desktop.
  ///
  /// In en, this message translates to:
  /// **'Desktop'**
  String get discPermSourceDesktop;

  /// Decision source tag for mobile.
  ///
  /// In en, this message translates to:
  /// **'Mobile'**
  String get discPermSourceMobile;

  /// Decision source tag for Feishu.
  ///
  /// In en, this message translates to:
  /// **'Feishu'**
  String get discPermSourceFeishu;

  /// Tooltip for the leading command button on the draft bar that toggles the terminal key bar.
  ///
  /// In en, this message translates to:
  /// **'Shortcut key bar'**
  String get terminalToggleKeyBar;

  /// Tooltip for the leading edit button on the key bar that switches back to the draft input bar.
  ///
  /// In en, this message translates to:
  /// **'Switch to draft'**
  String get terminalSwitchToDraft;

  /// Accessibility label for the floating right-edge ghost handle in the terminal.
  ///
  /// In en, this message translates to:
  /// **'One-hand menu: tap for actions, hold and drag for shortcuts'**
  String get terminalGhostTooltip;

  /// Ghost quick rail item to switch between active sessions.
  ///
  /// In en, this message translates to:
  /// **'Switch session'**
  String get terminalGhostSessions;

  /// Empty state text inside the active session switcher sheet.
  ///
  /// In en, this message translates to:
  /// **'No other active sessions'**
  String get terminalGhostSessionsEmpty;

  /// Ghost quick rail item to upload a photo or file into the terminal.
  ///
  /// In en, this message translates to:
  /// **'Attach file'**
  String get terminalGhostAttach;

  /// Ghost quick rail item to view generated images and media for this session.
  ///
  /// In en, this message translates to:
  /// **'Media'**
  String get terminalGhostMedia;

  /// Ghost quick rail item to inspect Git status and diffs for the current worktree.
  ///
  /// In en, this message translates to:
  /// **'Git changes'**
  String get terminalGhostGit;

  /// Center cancel zone hint when dragging inside the contextual radial shortcut ring.
  ///
  /// In en, this message translates to:
  /// **'Release to cancel'**
  String get terminalRadialCancel;

  /// Radial shortcut hint: background tasks.
  ///
  /// In en, this message translates to:
  /// **'Tasks'**
  String get terminalRadialTasks;

  /// Radial shortcut hint: expand details.
  ///
  /// In en, this message translates to:
  /// **'Expand'**
  String get terminalRadialExpand;

  /// Radial shortcut hint: send queued message immediately.
  ///
  /// In en, this message translates to:
  /// **'Send now'**
  String get terminalRadialSendNow;

  /// Radial shortcut hint: cycle agent mode.
  ///
  /// In en, this message translates to:
  /// **'Mode'**
  String get terminalRadialMode;

  /// Radial shortcut hint: send Ctrl+C.
  ///
  /// In en, this message translates to:
  /// **'Interrupt'**
  String get terminalRadialInterrupt;

  /// Radial shortcut hint: reverse history search.
  ///
  /// In en, this message translates to:
  /// **'History'**
  String get terminalRadialSearch;

  /// Radial shortcut hint: rewind conversation with double Esc.
  ///
  /// In en, this message translates to:
  /// **'Rewind'**
  String get terminalRadialRewind;

  /// Radial shortcut hint: toggle Codex transcript.
  ///
  /// In en, this message translates to:
  /// **'Transcript'**
  String get terminalRadialTranscript;

  /// Radial shortcut hint: switch plan mode.
  ///
  /// In en, this message translates to:
  /// **'Plan'**
  String get terminalRadialPlan;

  /// Radial shortcut hint: previous option.
  ///
  /// In en, this message translates to:
  /// **'Prev'**
  String get terminalRadialPrevOption;

  /// Radial shortcut hint: next option.
  ///
  /// In en, this message translates to:
  /// **'Next'**
  String get terminalRadialNextOption;

  /// Radial shortcut hint: answer prompt.
  ///
  /// In en, this message translates to:
  /// **'Answer'**
  String get terminalRadialAnswer;

  /// Radial shortcut hint: switch subagent.
  ///
  /// In en, this message translates to:
  /// **'Subagents'**
  String get terminalRadialSubagent;

  /// Radial shortcut hint: open prompt.
  ///
  /// In en, this message translates to:
  /// **'Prompt'**
  String get terminalRadialPrompt;

  /// Radial shortcut hint: clear terminal screen.
  ///
  /// In en, this message translates to:
  /// **'Clear'**
  String get terminalRadialClear;

  /// Radial shortcut hint: command palette.
  ///
  /// In en, this message translates to:
  /// **'Commands'**
  String get terminalRadialCommands;

  /// Radial shortcut hint: session timeline.
  ///
  /// In en, this message translates to:
  /// **'Timeline'**
  String get terminalRadialTimeline;

  /// Radial shortcut hint: switch model.
  ///
  /// In en, this message translates to:
  /// **'Model'**
  String get terminalRadialModel;

  /// Radial shortcut hint: session list.
  ///
  /// In en, this message translates to:
  /// **'Sessions'**
  String get terminalRadialSessions;

  /// Radial shortcut hint: shell Tab completion.
  ///
  /// In en, this message translates to:
  /// **'Complete'**
  String get terminalRadialComplete;

  /// Radial shortcut hint: jump to line start.
  ///
  /// In en, this message translates to:
  /// **'Start'**
  String get terminalRadialLineStart;

  /// Radial shortcut hint: jump to line end.
  ///
  /// In en, this message translates to:
  /// **'End'**
  String get terminalRadialLineEnd;

  /// Radial shortcut hint: send Ctrl+D EOF.
  ///
  /// In en, this message translates to:
  /// **'EOF'**
  String get terminalRadialEof;

  /// Section title for current session context bar inside the context meter sheet.
  ///
  /// In en, this message translates to:
  /// **'Session context'**
  String get chatContextSheetCurrent;

  /// Section title for 5h/7d agent plan quota inside the context meter sheet.
  ///
  /// In en, this message translates to:
  /// **'Plan quota'**
  String get chatContextSheetQuota;

  /// Warning note shown in the context meter sheet when usage reaches 90% or above.
  ///
  /// In en, this message translates to:
  /// **'Context is nearly full. Compact soon to avoid losing details.'**
  String get chatContextSheetHighWarn;

  /// Section title for phone-ratio macOS virtual display in the display picker.
  ///
  /// In en, this message translates to:
  /// **'Phone virtual display'**
  String get deskVirtualSection;

  /// Switch title to create or destroy a phone-proportioned macOS virtual display.
  ///
  /// In en, this message translates to:
  /// **'Match phone aspect ratio'**
  String get deskVirtualToggle;

  /// Subtitle when phone virtual display is disabled.
  ///
  /// In en, this message translates to:
  /// **'Off (using physical display)'**
  String get deskVirtualOffHint;

  /// Active virtual display logical size and refresh rate summary.
  ///
  /// In en, this message translates to:
  /// **'{width} × {height} {fps}Hz'**
  String deskVirtualSpec(int width, int height, int fps);

  /// Label for logical viewport scale density presets on virtual display.
  ///
  /// In en, this message translates to:
  /// **'Scale density'**
  String get deskVirtualDensity;

  /// Compact virtual display density preset (larger UI elements).
  ///
  /// In en, this message translates to:
  /// **'Compact'**
  String get deskVirtualDensityCompact;

  /// Standard recommended virtual display density preset.
  ///
  /// In en, this message translates to:
  /// **'Standard'**
  String get deskVirtualDensityStandard;

  /// Wide virtual display density preset (more desktop content).
  ///
  /// In en, this message translates to:
  /// **'Wide'**
  String get deskVirtualDensityWide;

  /// Switch title to temporarily promote the virtual display as main display so Dock follows.
  ///
  /// In en, this message translates to:
  /// **'Temporary main display'**
  String get deskVirtualPrimary;

  /// Subtitle explaining that main display is automatically restored when disconnecting.
  ///
  /// In en, this message translates to:
  /// **'Moves Dock & menu bar here; restores on exit'**
  String get deskVirtualPrimaryHint;

  /// Action button to move the frontmost Mac window onto the virtual display.
  ///
  /// In en, this message translates to:
  /// **'Move active window here'**
  String get deskVirtualMoveWindow;

  /// Toast message shown after moving the frontmost window to the virtual display.
  ///
  /// In en, this message translates to:
  /// **'Active window moved to virtual display'**
  String get deskVirtualMoved;

  /// Toolbar button tooltip to shrink fullscreen desktop into a terminal 2D PiP window.
  ///
  /// In en, this message translates to:
  /// **'Shrink to PiP'**
  String get deskShrinkToPip;

  /// Ghost rail button to open the 2D desktop PiP floating window inside terminal.
  ///
  /// In en, this message translates to:
  /// **'Desk PiP'**
  String get terminalGhostDeskPip;

  /// Ghost rail label when the 2D desktop PiP floating window is currently open.
  ///
  /// In en, this message translates to:
  /// **'PiP active'**
  String get terminalGhostDeskPipActive;

  /// Short PiP topbar label when streaming the phone virtual display.
  ///
  /// In en, this message translates to:
  /// **'Virtual'**
  String get deskPipTitleVirtual;

  /// Default PiP topbar title when streaming a desktop display.
  ///
  /// In en, this message translates to:
  /// **'Desk PiP'**
  String get deskPipTitleDesktop;

  /// Compact badge inside PiP indicating watch-only mode.
  ///
  /// In en, this message translates to:
  /// **'Double-tap for trackpad'**
  String get deskPipWatchMode;

  /// Compact badge inside PiP indicating default trackpad control mode.
  ///
  /// In en, this message translates to:
  /// **'Trackpad'**
  String get deskPipControlMode;

  /// Tooltip for PiP button toggling between trackpad mode and watch-only mode.
  ///
  /// In en, this message translates to:
  /// **'Toggle trackpad / watch'**
  String get deskPipToggleControl;

  /// Tooltip for PiP button switching between virtual display, displays, and windows.
  ///
  /// In en, this message translates to:
  /// **'Switch source'**
  String get deskPipSwitchSource;

  /// Tooltip for PiP button collapsing the floating window to the screen edge.
  ///
  /// In en, this message translates to:
  /// **'Dock to edge'**
  String get deskPipDockEdge;

  /// Tooltip for PiP button expanding seamlessly into fullscreen remote desktop.
  ///
  /// In en, this message translates to:
  /// **'Expand fullscreen'**
  String get deskPipExpandFull;

  /// Tooltip for PiP close button.
  ///
  /// In en, this message translates to:
  /// **'Close PiP'**
  String get deskPipClose;

  /// Loading label shown inside the PiP window while establishing the stream.
  ///
  /// In en, this message translates to:
  /// **'Connecting desktop…'**
  String get deskPipConnecting;

  /// Error label shown inside the PiP window when the desktop stream fails.
  ///
  /// In en, this message translates to:
  /// **'Desk PiP unavailable'**
  String get deskPipUnavailable;

  /// Retry button label inside the PiP window.
  ///
  /// In en, this message translates to:
  /// **'Retry'**
  String get deskPipRetry;

  /// Toolbar button tooltip to cycle between connected physical and virtual displays.
  ///
  /// In en, this message translates to:
  /// **'Switch display'**
  String get deskSwitchDisplay;

  /// Quick pill button on the virtual display to pull the frontmost macOS window onto the virtual display.
  ///
  /// In en, this message translates to:
  /// **'Move active'**
  String get deskVirtualQuickMoveActive;

  /// Quick pill button on the virtual display to choose any running macOS window to move onto the virtual display.
  ///
  /// In en, this message translates to:
  /// **'Pick window'**
  String get deskVirtualQuickPickWindow;

  /// Quick pill button on the virtual display to trigger macOS Spotlight (Cmd+Space) and open the keyboard.
  ///
  /// In en, this message translates to:
  /// **'Spotlight'**
  String get deskVirtualQuickSpotlight;

  /// Bottom sheet section title listing running macOS windows that can be moved onto the phone virtual display.
  ///
  /// In en, this message translates to:
  /// **'Move window to virtual display'**
  String get deskVirtualPickWindowTitle;

  /// Toast shown after moving a specific macOS window onto the phone virtual display.
  ///
  /// In en, this message translates to:
  /// **'Moved \"{name}\" to virtual display'**
  String deskVirtualMovedNamed(String name);

  /// Compact inline quote preview when no author name is available.
  ///
  /// In en, this message translates to:
  /// **'Reply: {summary}'**
  String discReplyPrefix(String summary);

  /// Compact inline quote preview with author name, clickable to jump to the quoted message.
  ///
  /// In en, this message translates to:
  /// **'Reply to {author}: {summary}'**
  String discReplyTo(String author, String summary);

  /// Tooltip and action label to remove an image or file from the composer attachment tray.
  ///
  /// In en, this message translates to:
  /// **'Remove attachment'**
  String get composerRemoveAttachment;

  /// Fallback label describing how many attachments are attached when sending without text.
  ///
  /// In en, this message translates to:
  /// **'{count, plural, one {{count} attachment} other {{count} attachments}}'**
  String composerAttachmentCount(int count);

  /// Section caption above the uploaded remote Mac path in the composer attachment preview sheet.
  ///
  /// In en, this message translates to:
  /// **'Saved on Mac'**
  String get composerAttachmentPathLabel;

  /// Status line in the attachment preview sheet for a photo that will be uploaded upon sending.
  ///
  /// In en, this message translates to:
  /// **'Uploads to Mac when sent'**
  String get composerAttachmentPendingPath;

  /// Action in the attachment preview sheet to insert a numbered reference like #1 into the composer text.
  ///
  /// In en, this message translates to:
  /// **'Insert #{index}'**
  String composerInsertRef(int index);

  /// Action in the attachment preview sheet to remove the tray item and insert its escaped Mac path at the text cursor.
  ///
  /// In en, this message translates to:
  /// **'Insert path into text'**
  String get composerInsertPath;

  /// Action in the attachment preview sheet to copy the remote Mac path to the phone clipboard.
  ///
  /// In en, this message translates to:
  /// **'Copy path'**
  String get composerCopyPath;

  /// Notice shown after copying an attachment’s remote Mac path.
  ///
  /// In en, this message translates to:
  /// **'Path copied'**
  String get composerPathCopied;

  /// Badge for a bot running in strict read-only mode.
  ///
  /// In en, this message translates to:
  /// **'Read-only'**
  String get botPermReadOnly;

  /// Badge for a bot that asks for approval before writes.
  ///
  /// In en, this message translates to:
  /// **'Confirm'**
  String get botPermAsk;

  /// Badge for a bot that auto-executes inside its workspace sandbox.
  ///
  /// In en, this message translates to:
  /// **'Workspace'**
  String get botPermWorkspace;

  /// Badge for a bot that runs without asking for approval.
  ///
  /// In en, this message translates to:
  /// **'Auto'**
  String get botPermSkip;

  /// Name of the built-in toolbar key that opens reusable prompt snippets.
  ///
  /// In en, this message translates to:
  /// **'Prompt snippets'**
  String get keysSnippets;

  /// Title and tooltip for reusable prompt snippets.
  ///
  /// In en, this message translates to:
  /// **'Snippets'**
  String get snippetsTitle;

  /// Placeholder text for searching snippets in the mobile sheet.
  ///
  /// In en, this message translates to:
  /// **'Search snippets…'**
  String get snippetsSearchHint;

  /// Heading for creating a new snippet.
  ///
  /// In en, this message translates to:
  /// **'New Snippet'**
  String get snippetsNew;

  /// Heading and menu action for editing an existing snippet.
  ///
  /// In en, this message translates to:
  /// **'Edit Snippet'**
  String get snippetsEdit;

  /// Label for optional snippet title input.
  ///
  /// In en, this message translates to:
  /// **'Title (optional)'**
  String get snippetsTitleLabel;

  /// Placeholder for optional snippet title input.
  ///
  /// In en, this message translates to:
  /// **'e.g. Review code'**
  String get snippetsTitleHint;

  /// Label for snippet content input.
  ///
  /// In en, this message translates to:
  /// **'Content'**
  String get snippetsBodyLabel;

  /// Placeholder for snippet content input.
  ///
  /// In en, this message translates to:
  /// **'Enter a reusable prompt…'**
  String get snippetsBodyHint;

  /// Action to pin a snippet to the top.
  ///
  /// In en, this message translates to:
  /// **'Pin'**
  String get snippetsPin;

  /// Action to unpin a snippet.
  ///
  /// In en, this message translates to:
  /// **'Unpin'**
  String get snippetsUnpin;

  /// Toggle label inside the snippet editor to pin to top.
  ///
  /// In en, this message translates to:
  /// **'Pin to top'**
  String get snippetsPinToggle;

  /// Action to insert a snippet into the composer without sending.
  ///
  /// In en, this message translates to:
  /// **'Insert'**
  String get snippetsInsert;

  /// Tooltip for toggling snippet management controls (pin, reorder, edit, delete).
  ///
  /// In en, this message translates to:
  /// **'Manage snippets'**
  String get snippetsManage;

  /// Tooltip for exiting snippet management mode.
  ///
  /// In en, this message translates to:
  /// **'Done managing'**
  String get snippetsExitManage;

  /// Tooltip for moving a snippet up within its group.
  ///
  /// In en, this message translates to:
  /// **'Move up'**
  String get snippetsMoveUp;

  /// Tooltip for moving a snippet down within its group.
  ///
  /// In en, this message translates to:
  /// **'Move down'**
  String get snippetsMoveDown;

  /// Action to send a snippet directly.
  ///
  /// In en, this message translates to:
  /// **'Send directly'**
  String get snippetsSend;

  /// Menu action to copy full snippet text.
  ///
  /// In en, this message translates to:
  /// **'Copy text'**
  String get snippetsCopy;

  /// Toast after copying snippet text.
  ///
  /// In en, this message translates to:
  /// **'Snippet copied'**
  String get snippetsCopied;

  /// Menu action to delete a snippet.
  ///
  /// In en, this message translates to:
  /// **'Delete snippet'**
  String get snippetsDelete;

  /// Confirmation title before deleting a snippet.
  ///
  /// In en, this message translates to:
  /// **'Delete snippet?'**
  String get snippetsDeleteConfirmTitle;

  /// Confirmation body before deleting a snippet.
  ///
  /// In en, this message translates to:
  /// **'This deletes “{title}” from both Mac and phone.'**
  String snippetsDeleteConfirmBody(String title);

  /// Empty state when there are no snippets.
  ///
  /// In en, this message translates to:
  /// **'No snippets yet. Tap + to create one.'**
  String get snippetsEmpty;

  /// Empty state when search matches no snippets.
  ///
  /// In en, this message translates to:
  /// **'No matching snippets'**
  String get snippetsNoMatch;

  /// Read-only banner shown when connected to an older Mac host without snippet sync.
  ///
  /// In en, this message translates to:
  /// **'Update Posse on Mac to edit and sync snippets'**
  String get snippetsUpgradeHint;

  /// Read-only banner shown when disconnected from the host.
  ///
  /// In en, this message translates to:
  /// **'Offline read-only mode. Connect to Mac to edit and sync.'**
  String get snippetsOfflineHint;

  /// Confirmation title when sending a snippet directly to a plain shell terminal.
  ///
  /// In en, this message translates to:
  /// **'Send directly to shell?'**
  String get snippetsSendShellTitle;

  /// Confirmation body when sending a snippet directly to a plain shell terminal.
  ///
  /// In en, this message translates to:
  /// **'This terminal is not running an AI agent. Sending directly will press Enter and run this text as a command.'**
  String get snippetsSendShellBody;

  /// Confirmation title when sending a snippet directly to a bot chat synced to a Feishu group.
  ///
  /// In en, this message translates to:
  /// **'Send directly to Feishu group?'**
  String get snippetsSendLarkTitle;

  /// Confirmation body when sending a snippet directly to a bot chat synced to a Feishu group.
  ///
  /// In en, this message translates to:
  /// **'This chat syncs messages to the Feishu group. Sending directly will post this snippet to the group chat.'**
  String get snippetsSendLarkBody;

  /// Notice when blocking direct snippet send while an agent waits for approval.
  ///
  /// In en, this message translates to:
  /// **'Agent is waiting for confirmation. Handle the prompt before sending.'**
  String get snippetsAgentWaiting;

  /// Default seeded prompt snippet title for code review.
  ///
  /// In en, this message translates to:
  /// **'Review Code'**
  String get snippetsDefaultReviewTitle;

  /// Default seeded prompt snippet content for code review.
  ///
  /// In en, this message translates to:
  /// **'Review the current changes and highlight potential bugs, edge cases, concurrency hazards, and regressions, ordered by severity with concrete fixes.'**
  String get snippetsDefaultReviewText;

  /// Default seeded prompt snippet title asking the agent to restate intent before editing.
  ///
  /// In en, this message translates to:
  /// **'Restate Goal First'**
  String get snippetsDefaultRestateTitle;

  /// Default seeded prompt snippet content asking the agent to restate intent before editing.
  ///
  /// In en, this message translates to:
  /// **'Do not edit code yet. First restate my goal in your own words, list the affected scope, and outline your plan for confirmation.'**
  String get snippetsDefaultRestateText;

  /// Default seeded prompt snippet title for summarizing edits and verification.
  ///
  /// In en, this message translates to:
  /// **'Summarize Changes'**
  String get snippetsDefaultSummaryTitle;

  /// Default seeded prompt snippet content for summarizing edits and verification.
  ///
  /// In en, this message translates to:
  /// **'Concisely summarize the modified files, root causes, and verification performed; list any unverified items or remaining risks separately.'**
  String get snippetsDefaultSummaryText;

  /// Header title of the queued messages tray above the composer.
  ///
  /// In en, this message translates to:
  /// **'Queued messages'**
  String get chatQueueTitle;

  /// Subtitle of the queued messages tray while waiting for the active turn.
  ///
  /// In en, this message translates to:
  /// **'Waiting for current reply to finish'**
  String get chatQueueWaiting;

  /// Subtitle of the queued messages tray while a permission approval is pending.
  ///
  /// In en, this message translates to:
  /// **'Waiting for tool approval'**
  String get chatQueueWaitingApproval;

  /// Subtitle of the queued messages tray when delivery is paused.
  ///
  /// In en, this message translates to:
  /// **'Paused — tap Resume to continue'**
  String get chatQueuePaused;

  /// Button that resumes sending paused queued messages.
  ///
  /// In en, this message translates to:
  /// **'Resume'**
  String get chatQueueResume;

  /// Tooltip for sending a queued message immediately.
  ///
  /// In en, this message translates to:
  /// **'Send now'**
  String get chatQueueSendNow;

  /// Tooltip for recalling a queued message back into the composer.
  ///
  /// In en, this message translates to:
  /// **'Edit draft'**
  String get chatQueueRecall;

  /// Tooltip for removing a queued message.
  ///
  /// In en, this message translates to:
  /// **'Remove'**
  String get chatQueueRemove;

  /// Tooltip for cancelling an external queued execution.
  ///
  /// In en, this message translates to:
  /// **'Cancel execution'**
  String get chatQueueCancelExec;

  /// Tooltip for preempting the active execution with an external queued execution.
  ///
  /// In en, this message translates to:
  /// **'Preempt now'**
  String get chatQueuePreempt;

  /// Compact tag on a queued draft that will also sync to the Feishu group.
  ///
  /// In en, this message translates to:
  /// **'To Feishu'**
  String get chatQueueSyncLarkTag;

  /// Composer placeholder when sending adds a message to the queue.
  ///
  /// In en, this message translates to:
  /// **'Queue a message for {who}…'**
  String chatQueueReplyHint(String who);

  /// Error shown when an older daemon rejects a queued draft containing recalled attachments.
  ///
  /// In en, this message translates to:
  /// **'This desktop version does not support recalled attachments. Remove them before retrying.'**
  String get chatQueueRecalledOldDesktop;

  /// Tooltip for the red square soft-stop button in the composer.
  ///
  /// In en, this message translates to:
  /// **'Stop current reply'**
  String get chatSoftStop;

  /// Summary shown in the Todo bar when every item is completed.
  ///
  /// In en, this message translates to:
  /// **'All tasks completed'**
  String get chatTodoAllDone;

  /// Tooltip for dismissing the Todo bar.
  ///
  /// In en, this message translates to:
  /// **'Dismiss task list'**
  String get chatTodoDismiss;

  /// Summary text for running background tasks.
  ///
  /// In en, this message translates to:
  /// **'{count} background running'**
  String chatTasksRunningSummary(int count);

  /// Compact pill badge count for running background tasks.
  ///
  /// In en, this message translates to:
  /// **'{count} running'**
  String chatTasksRunningBadge(int count);

  /// Summary text when only recently finished background tasks remain.
  ///
  /// In en, this message translates to:
  /// **'{count} background finished'**
  String chatTasksEndedSummary(int count);

  /// Compact pill badge count for recently finished background tasks.
  ///
  /// In en, this message translates to:
  /// **'{count} done'**
  String chatTasksEndedBadge(int count);

  /// Fallback line when running count exceeds visible listed tasks.
  ///
  /// In en, this message translates to:
  /// **'{count} more background tasks'**
  String chatTasksMoreUntracked(int count);

  /// Tooltip for dismissing finished background tasks capsule.
  ///
  /// In en, this message translates to:
  /// **'Dismiss tasks'**
  String get chatTasksDismiss;

  /// Tooltip for opening the session terminal from the tasks bar.
  ///
  /// In en, this message translates to:
  /// **'Open terminal'**
  String get chatTasksOpenTerminal;

  /// Status label for a running background task.
  ///
  /// In en, this message translates to:
  /// **'Running'**
  String get chatTaskStatusRunning;

  /// Status label for a completed background task.
  ///
  /// In en, this message translates to:
  /// **'Done'**
  String get chatTaskStatusCompleted;

  /// Status label for a failed background task.
  ///
  /// In en, this message translates to:
  /// **'Failed'**
  String get chatTaskStatusFailed;

  /// Status label for a stopped background task.
  ///
  /// In en, this message translates to:
  /// **'Stopped'**
  String get chatTaskStatusStopped;

  /// Status label for a failed background task with an exit code.
  ///
  /// In en, this message translates to:
  /// **'Exit {code}'**
  String chatTaskStatusExitCode(int code);

  /// Kind tag for a shell background task.
  ///
  /// In en, this message translates to:
  /// **'shell'**
  String get chatTaskKindShell;

  /// Kind tag for a daemon background task.
  ///
  /// In en, this message translates to:
  /// **'daemon'**
  String get chatTaskKindDaemon;

  /// Kind tag for a cron background task.
  ///
  /// In en, this message translates to:
  /// **'cron'**
  String get chatTaskKindCron;

  /// Kind tag for a subagent background task.
  ///
  /// In en, this message translates to:
  /// **'subagent'**
  String get chatTaskKindSubagent;

  /// Kind tag for a dispatched posse task worker.
  ///
  /// In en, this message translates to:
  /// **'worker'**
  String get chatTaskKindWorker;

  /// Kind tag for a monitor background task.
  ///
  /// In en, this message translates to:
  /// **'monitor'**
  String get chatTaskKindMonitor;

  /// Fallback kind tag for an unknown background task.
  ///
  /// In en, this message translates to:
  /// **'task'**
  String get chatTaskKindUnknown;

  /// Secondary description for the allow-once permission option.
  ///
  /// In en, this message translates to:
  /// **'Allow this tool call once'**
  String get chatPermAllowDetail;

  /// Label for allowing similar tool calls for the current turn.
  ///
  /// In en, this message translates to:
  /// **'Allow for this turn'**
  String get chatPermAllowRound;

  /// Secondary description for the allow-round permission option.
  ///
  /// In en, this message translates to:
  /// **'Applies only to the current reply'**
  String get chatPermAllowRoundDetail;

  /// Label for allowing similar tool calls for the rest of the session.
  ///
  /// In en, this message translates to:
  /// **'Allow in this session'**
  String get chatPermAllowSession;

  /// Secondary description for the deny permission option.
  ///
  /// In en, this message translates to:
  /// **'Block this command and let the assistant adjust'**
  String get chatPermDenyDetail;

  /// Warning listing blocked or dangerous command segments in a permission request.
  ///
  /// In en, this message translates to:
  /// **'Restricted segments: {segments}'**
  String chatPermBlockedWarning(String segments);

  /// Button that expands a folded command preview in a permission card.
  ///
  /// In en, this message translates to:
  /// **'Show full command'**
  String get chatPermExpandCommand;

  /// Button that collapses an expanded command preview in a permission card.
  ///
  /// In en, this message translates to:
  /// **'Collapse command'**
  String get chatPermCollapseCommand;

  /// Tooltip for copying the command from a permission card.
  ///
  /// In en, this message translates to:
  /// **'Copy command'**
  String get chatPermCopyCommand;

  /// Tooltip for opening the worker terminal from a permission card.
  ///
  /// In en, this message translates to:
  /// **'Open terminal'**
  String get chatPermPeekTerminal;

  /// Title of the context breakdown bottom sheet.
  ///
  /// In en, this message translates to:
  /// **'Context'**
  String get chatContextTitle;

  /// Context breakdown overview with percentage used.
  ///
  /// In en, this message translates to:
  /// **'{percent}% used'**
  String chatContextUsedPct(int percent);

  /// Context breakdown overview when only token count is known.
  ///
  /// In en, this message translates to:
  /// **'{used} used'**
  String chatContextUsedOnly(String used);

  /// Notice when the host has no context breakdown data.
  ///
  /// In en, this message translates to:
  /// **'Context breakdown unavailable'**
  String get chatContextUnavailable;

  /// Loading message inside the context breakdown sheet.
  ///
  /// In en, this message translates to:
  /// **'Loading context breakdown…'**
  String get chatContextLoading;

  /// Label showing the auto-compact token threshold.
  ///
  /// In en, this message translates to:
  /// **'Auto-compact at {threshold}'**
  String chatContextAutoCompact(String threshold);

  /// Label for remaining free space in the context window.
  ///
  /// In en, this message translates to:
  /// **'Free space'**
  String get chatContextFreeSpace;

  /// Section header for deferred context categories.
  ///
  /// In en, this message translates to:
  /// **'Deferred'**
  String get chatContextDeferred;

  /// Context category label for conversation messages.
  ///
  /// In en, this message translates to:
  /// **'Messages'**
  String get chatContextCatMessages;

  /// Context category label for system tools.
  ///
  /// In en, this message translates to:
  /// **'System tools'**
  String get chatContextCatSystemTools;

  /// Context category label for system prompt.
  ///
  /// In en, this message translates to:
  /// **'System prompt'**
  String get chatContextCatSystemPrompt;

  /// Context category label for MCP tools.
  ///
  /// In en, this message translates to:
  /// **'MCP tools'**
  String get chatContextCatMcpTools;

  /// Context category label for skills.
  ///
  /// In en, this message translates to:
  /// **'Skills'**
  String get chatContextCatSkills;

  /// Context category label for MCP instructions.
  ///
  /// In en, this message translates to:
  /// **'MCP instructions'**
  String get chatContextCatMcpInstructions;

  /// Context category label for memory files.
  ///
  /// In en, this message translates to:
  /// **'Memory files'**
  String get chatContextCatMemoryFiles;

  /// Context category label for auto-compact buffer.
  ///
  /// In en, this message translates to:
  /// **'Auto-compact buffer'**
  String get chatContextCatAutoCompact;

  /// Context category label for free space.
  ///
  /// In en, this message translates to:
  /// **'Free space'**
  String get chatContextCatFreeSpace;

  /// Context category label for deferred MCP tools.
  ///
  /// In en, this message translates to:
  /// **'MCP tools (deferred)'**
  String get chatContextCatMcpDeferred;

  /// Context category label for deferred system tools.
  ///
  /// In en, this message translates to:
  /// **'System tools (deferred)'**
  String get chatContextCatSystemDeferred;

  /// AppBar title of the read-only task report page.
  ///
  /// In en, this message translates to:
  /// **'Task Report'**
  String get chatTaskReportTitle;

  /// Toast shown when task.show returns not found.
  ///
  /// In en, this message translates to:
  /// **'Task {taskId} not found'**
  String chatTaskNotFound(String taskId);

  /// Toast shown when a task has neither live terminal, report, nor native session.
  ///
  /// In en, this message translates to:
  /// **'No live terminal, report, or session found for {taskId}'**
  String chatTaskJumpUnavailable(String taskId);

  /// Centered subtle divider showing how long a turn took when at least 10 seconds.
  ///
  /// In en, this message translates to:
  /// **'Worked {duration}'**
  String chatWorkedDuration(String duration);

  /// Button on a Feishu Card 2.0 table bar that opens the full-screen table preview.
  ///
  /// In en, this message translates to:
  /// **'Expand table'**
  String get discExtCardZoomTable;

  /// Toggle button on a Feishu Card 2.0 to expand raw fallback text.
  ///
  /// In en, this message translates to:
  /// **'View raw text'**
  String get discExtCardShowRaw;

  /// Toggle button on a Feishu Card 2.0 to collapse raw fallback text.
  ///
  /// In en, this message translates to:
  /// **'Hide raw text'**
  String get discExtCardHideRaw;

  /// Subtle footer label on a read-only Feishu Card 2.0.
  ///
  /// In en, this message translates to:
  /// **'Feishu card · Read-only'**
  String get discExtCardReadOnlyFoot;

  /// Short label on the Feishu sync toggle when sending locally only.
  ///
  /// In en, this message translates to:
  /// **'Local only'**
  String get discLarkLocalShort;

  /// Context breakdown category label for cached input tokens.
  ///
  /// In en, this message translates to:
  /// **'Cached input'**
  String get chatContextCatCachedInput;

  /// Context breakdown category label for cache creation input tokens.
  ///
  /// In en, this message translates to:
  /// **'Cache write'**
  String get chatContextCatCacheWrite;

  /// Context breakdown category label for uncached new input tokens.
  ///
  /// In en, this message translates to:
  /// **'New input'**
  String get chatContextCatNewInput;

  /// Context breakdown category label for output tokens.
  ///
  /// In en, this message translates to:
  /// **'Output'**
  String get chatContextCatOutput;

  /// Context breakdown category label for reasoning tokens.
  ///
  /// In en, this message translates to:
  /// **'Reasoning'**
  String get chatContextCatReasoning;

  /// Context breakdown category label for rule files.
  ///
  /// In en, this message translates to:
  /// **'Rules'**
  String get chatContextCatRules;

  /// Context breakdown category label for custom sub-agents.
  ///
  /// In en, this message translates to:
  /// **'Custom agents'**
  String get chatContextCatCustomAgents;

  /// Context breakdown category label for slash commands.
  ///
  /// In en, this message translates to:
  /// **'Slash commands'**
  String get chatContextCatSlashCommands;

  /// Context breakdown category label for summarized conversation context.
  ///
  /// In en, this message translates to:
  /// **'Summarized conversation'**
  String get chatContextCatSummarized;

  /// Context breakdown collapsible section label for configured MCP servers.
  ///
  /// In en, this message translates to:
  /// **'MCP servers'**
  String get chatContextSecMcpServers;

  /// Safe fallback notice shown instead of rendering truncated SVGs larger than 512 KB.
  ///
  /// In en, this message translates to:
  /// **'SVG is over 512 KB; view source or save to open'**
  String get filesSvgTooLarge;
}

class _AppLocalizationsDelegate
    extends LocalizationsDelegate<AppLocalizations> {
  const _AppLocalizationsDelegate();

  @override
  Future<AppLocalizations> load(Locale locale) {
    return SynchronousFuture<AppLocalizations>(lookupAppLocalizations(locale));
  }

  @override
  bool isSupported(Locale locale) =>
      <String>['en', 'zh'].contains(locale.languageCode);

  @override
  bool shouldReload(_AppLocalizationsDelegate old) => false;
}

AppLocalizations lookupAppLocalizations(Locale locale) {
  // Lookup logic when only language code is specified.
  switch (locale.languageCode) {
    case 'en':
      return AppLocalizationsEn();
    case 'zh':
      return AppLocalizationsZh();
  }

  throw FlutterError(
    'AppLocalizations.delegate failed to load unsupported locale "$locale". This is likely '
    'an issue with the localizations generation tool. Please file an issue '
    'on GitHub with a reproducible sample app and the gen-l10n configuration '
    'that was used.',
  );
}
