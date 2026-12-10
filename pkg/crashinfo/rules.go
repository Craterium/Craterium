package crashinfo

import (
	"regexp"
	"strconv"
)

// Rule is one known cause. Pattern is matched against the whole text
// (multi-line mode); its named groups fill {name} (or {name|fallback}) in
// Title, Explain and Fix. Details are extra patterns whose groups fill names
// the pattern left empty. A group named "plugin" or "mod" names the culprit.
type Rule struct {
	ID      string
	Title   string
	Explain string
	Fix     string
	Pattern *regexp.Regexp
	Details []*regexp.Regexp
	// Derive computes more values from the groups (Java versions).
	Derive func(v map[string]string)
	// Permanent: it happens again on every start; restarting does not help.
	Permanent bool
	// Minor: the server usually keeps running with it.
	Minor bool
	// Priority orders matches: the most specific cause first.
	Priority int
}

func re(s string) *regexp.Regexp { return regexp.MustCompile(`(?m)` + s) }

// javaFromClass turns a class file version (65) into a Java release ("Java 21").
func javaFromClass(group, into string) func(map[string]string) {
	return func(v map[string]string) {
		if n, err := strconv.Atoi(v[group]); err == nil && n > 44 {
			v[into] = "Java " + strconv.Itoa(n-44)
		}
	}
}

// Rules are the known causes. Keep each explanation short and plain, and the
// fix something a server owner can do in the panel.
var Rules = []Rule{
	// ---- start-up and environment ----
	{
		ID: "eula", Priority: 100, Permanent: true,
		Title:   "The Minecraft EULA is not accepted",
		Explain: "The server stops at once until eula.txt says eula=true.",
		Fix:     "Open eula.txt in the file manager and set eula=true, or reinstall the server and accept the EULA.",
		Pattern: re(`You need to agree to the EULA in order to run the server`),
	},
	{
		ID: "java_too_old", Priority: 100, Permanent: true,
		Title:   "{have|Java} is too old for this server",
		Explain: "The server (or a plugin or mod) was built for {java|a newer Java}, but it was started with {have|an older one}.",
		Fix:     "Change the server's Java to {java|a newer release} or newer (Settings, Java), then start it again.",
		Pattern: re(`UnsupportedClassVersionError: \S+ has been compiled by a more recent version of the Java Runtime \(class file version (?P<want>\d+)\.\d+\), this version of the Java Runtime only recognizes class file versions up to (?P<got>\d+)\.\d+`),
		Derive: func(v map[string]string) {
			javaFromClass("want", "java")(v)
			javaFromClass("got", "have")(v)
		},
	},
	{
		ID: "java_too_old_legacy", Priority: 99, Permanent: true,
		Title:   "Java is too old for this server",
		Explain: "Part of the server was built for {java|a newer Java}, which the Java it was started with cannot run.",
		Fix:     "Change the server's Java to {java|a newer release} or newer, then start it again.",
		Pattern: re(`Unsupported major\.minor version (?P<want>\d+)\.\d+`),
		Derive:  javaFromClass("want", "java"),
	},
	{
		ID: "java_unsupported", Priority: 99, Permanent: true,
		Title:   "This server does not run on {have|this Java}",
		Explain: "The server checked the Java version at start and refused it: {rest|}",
		Fix:     "Change the server's Java to the release it asks for, then start it again.",
		Pattern: re(`Unsupported Java detected \((?P<got>\d+)\.\d+\)\.(?P<rest>[^\n]*)`),
		Derive:  javaFromClass("got", "have"),
	},
	{
		ID: "java_too_new", Priority: 98, Permanent: true,
		Title:   "{have|Java} is too new for this server",
		Explain: "The server or one of its mods reads Java class files and does not know {have|this Java release} yet. Old Minecraft releases and old mod loaders need an older Java.",
		Fix:     "Change the server's Java to an older release (Java 8 for Minecraft 1.16 and older, 17 for 1.17 to 1.20.4, 21 for newer), or update the mod loader.",
		Pattern: re(`Unsupported class file major version (?P<got>\d+)`),
		Derive:  javaFromClass("got", "have"),
	},
	{
		ID: "java_too_new_loader", Priority: 98, Permanent: true,
		Title:   "Java is too new for this server",
		Explain: "Minecraft 1.16 and older (and their Forge) expect Java 8 and fail with newer Java.",
		Fix:     "Change the server's Java to Java 8, then start it again.",
		Pattern: re(`ClassLoaders\$AppClassLoader cannot be cast to (?:class )?java\.net\.URLClassLoader`),
	},
	{
		ID: "port_in_use", Priority: 95,
		Title:   "Port {port|of the server} is already in use",
		Explain: "Another program, often an older copy of this server that has not exited yet, already listens on the server's port.",
		Fix:     "Wait a minute and start again. If it keeps happening, look for a leftover Java process on the node, or check that no other server uses the same port (Settings, ports).",
		Pattern: re(`\*\*\*\* FAILED TO BIND TO PORT|BindException: Address already in use|bind\(\.\.\) failed: Address already in use`),
		Details: []*regexp.Regexp{re(`Starting Minecraft server on [^\n:]*:(?P<port>\d+)`)},
	},
	{
		ID: "port_denied", Priority: 96, Permanent: true,
		Title:   "Not allowed to open the port",
		Explain: "Ports below 1024 need special rights, which the server does not have.",
		Fix:     "Use a port of 1024 or higher in server.properties and in the plugin or mod that opens it.",
		Pattern: re(`BindException: Permission denied`),
	},
	{
		ID: "disk_full", Priority: 98, Permanent: true,
		Title:   "The disk is full",
		Explain: "The server could not write its files because the node's disk has no space left.",
		Fix:     "Free up space on the node: delete old backups, logs or unused worlds, then start the server again.",
		Pattern: re(`No space left on device|There is not enough space on the disk|Disk quota exceeded`),
	},
	{
		ID: "read_only", Priority: 97, Permanent: true,
		Title:   "The server folder is read-only",
		Explain: "The server could not write its files because the file system is mounted read-only, often after disk errors.",
		Fix:     "Check the node's disk (the system log names the error), fix or remount it, then start the server again.",
		Pattern: re(`Read-only file system`),
	},
	{
		ID: "access_denied", Priority: 90, Permanent: true,
		Title:   "No permission to a file",
		Explain: "The server is not allowed to read or write {path|one of its files}, usually because it belongs to another user (for example after copying files as root).",
		Fix:     "Give the file back to the user the server runs as (chown on the node), then start the server again.",
		Pattern: re(`AccessDeniedException: (?P<path>[^\s:]+)|FileNotFoundException: (?:[^\n(]+) \(Permission denied\)`),
	},
	{
		ID: "too_many_files", Priority: 90,
		Title:   "Too many open files",
		Explain: "The server reached the operating system's limit of open files, usually with many plugins, mods or players.",
		Fix:     "Raise the open file limit (LimitNOFILE for the agent's or panel's service, or nofile in limits.conf) to 65535 or more.",
		Pattern: re(`Too many open files`),
	},
	{
		ID: "session_lock", Priority: 85,
		Title:   "The world is open in another server",
		Explain: "Minecraft locks a world while a server uses it. Another server, or a copy of this one that has not exited yet, holds the lock.",
		Fix:     "Make sure no other server uses this world folder, wait for an old process to exit, then start again.",
		Pattern: re(`session\.lock: already locked|The directory is already locked|Failed to check session lock|DirectoryLock\$LockException`),
	},
	{
		ID: "corrupt_jar", Priority: 88, Permanent: true,
		Title:   "A jar file is damaged",
		Explain: "A jar ({plugin|the server jar or a plugin}) is incomplete or not a jar at all, often from an interrupted upload or download.",
		Fix:     "Upload the plugin or mod again, or reinstall the server to download its jar again.",
		Pattern: re(`Error: Invalid or corrupt jarfile|Unable to access jarfile|zip END header not found|ZipException: (?:zip file is empty|invalid LOC header|error in opening zip file|zip END header not found)`),
		Details: []*regexp.Regexp{re(`Could not load '?plugins/(?P<plugin>[^/'\s]+?)\.jar`)},
	},

	// ---- memory ----
	{
		ID: "oom_heap", Priority: 92,
		Title:   "Out of memory (Java heap)",
		Explain: "The server used all the memory it was given. Large worlds, many players or entities, chunk pre-generation and memory leaks in plugins or mods do this.",
		Fix:     "Give the server more RAM (Settings), reduce view distance or entity counts, and update plugins and mods. If it grows until it crashes every time, a plugin or mod probably leaks memory.",
		Pattern: re(`OutOfMemoryError: Java heap space`),
	},
	{
		ID: "oom_gc", Priority: 92,
		Title:   "Out of memory (garbage collector overloaded)",
		Explain: "The server spent almost all its time freeing memory and almost none running the game: its memory is full.",
		Fix:     "Give the server more RAM (Settings), reduce view distance or entity counts, and update plugins and mods.",
		Pattern: re(`OutOfMemoryError: GC overhead limit exceeded`),
	},
	{
		ID: "oom_metaspace", Priority: 92,
		Title:   "Out of memory for loaded code (Metaspace)",
		Explain: "The JVM ran out of room for loaded classes. Many mods, scripting plugins, or a plugin reloaded many times (/reload) do this.",
		Fix:     "Restart instead of using /reload, remove -XX:MaxMetaspaceSize from the Java flags if it is set, and update plugins and mods.",
		Pattern: re(`OutOfMemoryError: Metaspace`),
	},
	{
		ID: "oom_threads", Priority: 93,
		Title:   "Could not start more threads",
		Explain: "The server hit the limit on threads or processes. In Docker this is the container's process limit; a plugin or mod that starts a thread per task reaches it quickly.",
		Fix:     "Find the plugin or mod that starts so many threads (the console's thread names often say), update or remove it. On Docker, relaxed hardening raises the process limit (Settings, runtime).",
		Pattern: re(`OutOfMemoryError: unable to create (?:new )?native thread|Cannot create native thread|pthread_create failed \(EAGAIN\)`),
	},
	{
		ID: "oom_direct", Priority: 91,
		Title:   "Out of network buffer memory",
		Explain: "The server ran out of direct memory, which the network code uses. Many players, large packets or a leaking plugin do this.",
		Fix:     "Give the server more RAM and update plugins that handle packets (for example ProtocolLib or ViaVersion).",
		Pattern: re(`OutOfMemoryError: (?:Direct buffer memory|Cannot reserve \d+ bytes of direct buffer memory)`),
	},
	{
		ID: "native_memory", Priority: 94,
		Title:   "The node ran out of memory",
		Explain: "The JVM asked the operating system for memory and got none: the node itself has no free memory left, not just the server.",
		Fix:     "Give the server less RAM, stop other servers on the node, or add memory or swap to the node.",
		Pattern: re(`There is insufficient memory for the Java Runtime Environment to continue|Native memory allocation \((?:mmap|malloc)\) failed`),
	},
	{
		ID: "docker_oom", Priority: 94,
		Title:   "Killed for using too much memory",
		Explain: "The server's container used more than its {limit|} MB limit and the system killed it. Java uses memory beyond its heap (threads, network buffers, mods' native code).",
		Fix:     "Give the server more RAM (Settings); the container limit grows with it. Lots of mods need more room beyond the heap.",
		Pattern: re(`Out of memory:\S* the container hit its (?P<limit>\d+) MB limit`),
	},
	{
		ID: "killed", Priority: 84,
		Title:   "Killed by the operating system",
		Explain: "The server process was killed from outside (signal {signal|9}). On Linux this is usually the out-of-memory killer, when the node runs out of memory.",
		Fix:     "Check the node's memory (dmesg says \"Out of memory: Killed process\"). Give the server less RAM or stop other servers on the node.",
		Pattern: re(`killed by signal (?P<signal>9|SIGKILL)\b|signal: killed`),
	},
	{
		ID: "heap_reserve", Priority: 96, Permanent: true,
		Title:   "The JVM could not reserve the memory it was given",
		Explain: "The server was set to more RAM than the node can give it, or the heap settings contradict each other.",
		Fix:     "Lower the server's RAM (Settings) and check -Xms and -Xmx in the Java flags.",
		Pattern: re(`Could not reserve enough space for (?:\d+KB )?object heap|Invalid maximum heap size|Initial heap size set to a larger value than the maximum heap size`),
	},
	{
		ID: "jvm_option", Priority: 96, Permanent: true,
		Title:   "Unknown Java flag {opt|}",
		Explain: "The JVM did not start because of a flag it does not know. Some flags only exist in some Java releases or vendors.",
		Fix:     "Remove {opt|the flag} from the server's Java flags (Settings), then start it again.",
		Pattern: re(`Unrecognized (?:VM option '|option: )(?P<opt>[^'\s]+)`),
	},
	{
		ID: "jvm_native_crash", Priority: 60,
		Title:   "The Java runtime itself crashed",
		Explain: "The JVM crashed in native code ({frame|see the error log}). Faulty native libraries in mods, a JVM bug or bad RAM on the node do this.",
		Fix:     "Update Java and the server; if a library of a mod is named, update or remove that mod. Repeated crashes at random places can mean bad RAM.",
		Pattern: re(`^#\s+(?:SIGSEGV|SIGBUS|SIGILL|SIGFPE|EXCEPTION_ACCESS_VIOLATION)\b`),
		Details: []*regexp.Regexp{re(`Problematic frame:\n#\s*(?P<frame>[^\n]+)`)},
	},

	// ---- freezes ----
	{
		ID: "watchdog", Priority: 70,
		Title:   "The server froze for {secs|too long}",
		Explain: "One game tick took {secs|more than a minute} seconds instead of 0.05, so Minecraft's watchdog stopped the server. A plugin or mod stuck in a loop or waiting on the network, huge farms or contraptions, or a very slow disk do this.",
		Fix:     "Look at the stack trace for a plugin or mod name and update or remove it. If it is chunk loading or entities, find the area and clean it up. max-tick-time in server.properties changes the limit (-1 turns the watchdog off, which only hides the problem).",
		Pattern: re(`(?i:a single server tick took) (?P<secs>[\d.]+) seconds \(should be max 0\.05\)`),
	},
	{
		ID: "watchdog_paper", Priority: 69,
		Title:   "The server stopped responding",
		Explain: "The server's main thread was stuck, so the watchdog stopped it. The thread dump shows what it was doing; a plugin named there is the usual cause.",
		Fix:     "Look for a plugin name in the \"Server thread dump\" of the log and update or remove that plugin.",
		Pattern: re(`The server has stopped responding!`),
	},

	// ---- worlds ----
	{
		ID: "ticking_entity", Priority: 75,
		Title:   "An entity crashed the server ({entity|unknown})",
		Explain: "Updating one entity ({entity|unknown} at {pos|an unknown place}) threw an error. It happens again whenever that chunk loads.",
		Fix:     "Update the plugin or mod that adds or changes this entity. To get the server up, remove the entity: with a world editor, or by setting the right option of the mod or loader that removes erroring entities (Forge: removeErroringEntities in forge-server.toml).",
		Pattern: re(`^Description: Ticking entity`),
		Details: []*regexp.Regexp{re(`Entity Type: (?P<entity>[\w:./\-]+)`), re(`Entity's Exact location: (?P<pos>-?[\d.]+, -?[\d.]+, -?[\d.]+)`)},
	},
	{
		ID: "ticking_block", Priority: 75,
		Title:   "A block crashed the server ({block|unknown})",
		Explain: "Updating one block entity ({block|unknown} at {pos|an unknown place}) threw an error. It happens again whenever that chunk loads.",
		Fix:     "Update the plugin or mod that adds this block. To get the server up, remove the block with a world editor, or turn on removeErroringBlockEntities in forge-server.toml (Forge).",
		Pattern: re(`^Description: Ticking block entity`),
		Details: []*regexp.Regexp{re(`^\s+Name: (?P<block>[a-z0-9_.\-]+:[\w./\-]+) //`), re(`Block location: World: \((?P<pos>-?\d+,-?\d+,-?\d+)\)`)},
	},
	{
		ID: "chunk_corrupt", Priority: 62,
		Title:   "A damaged chunk",
		Explain: "A chunk in the world could not be read because its region file is damaged. A crash or a full disk while saving, or copying a world while the server ran, does this.",
		Fix:     "Restore the world from a backup (Backups tab). Without a backup, delete or regenerate the damaged region file (world/region/r.X.Z.mca) with a world editor; that area is lost.",
		Pattern: re(`Couldn't load chunk|Failed to (?:read|load) chunk|Exception reading \S+\.mca|Region file \S+ (?:is truncated|has truncated)|Invalid chunk data|Error reading chunk|Couldn't read chunk`),
	},
	{
		ID: "level_dat", Priority: 82, Permanent: true,
		Title:   "level.dat is damaged",
		Explain: "The world's main file could not be read. A crash or a full disk while saving does this.",
		Fix:     "Rename world/level.dat_old to level.dat in the file manager (keep the damaged file), or restore the world from a backup.",
		Pattern: re(`Exception reading [^\n]*level\.dat|Failed to load (?:data from )?level\.dat|Couldn't load level data|Failed to read level\.dat|level\.dat[^\n]*(?:Not in GZIP format|EOFException|ZipException)`),
	},
	{
		ID: "world_newer", Priority: 85, Permanent: true,
		Title:   "The world is from a newer Minecraft version",
		Explain: "The world was saved by a newer Minecraft than this server runs. Worlds can be upgraded, never downgraded.",
		Fix:     "Change the server to the version the world came from or newer (Settings, Software), or restore a backup taken before the upgrade.",
		Pattern: re(`attempted to load chunk saved with newer version of minecraft|(?i:world was saved (?:with|in) a newer version)|Tried to load a world from a newer version`),
	},
	{
		ID: "datapacks", Priority: 76, Permanent: true,
		Title:   "A data pack is broken",
		Explain: "The world's data packs have errors, so the world cannot load.",
		Fix:     "Remove or update the data pack named in the log (world/datapacks), then start again.",
		Pattern: re(`Failed to load datapacks, can't proceed with server load|Errors in currently selected data packs prevented the world from loading`),
	},
	{
		ID: "config_broken", Priority: 72, Permanent: true,
		Title:   "A config file has a syntax error",
		Explain: "{file|A config file} could not be read: a missing space after a colon, tabs instead of spaces, or an unclosed quote.",
		Fix:     "Open {file|the file} in the file manager, fix the line the log names (or delete the file to get a fresh default), then start again.",
		Pattern: re(`org\.yaml\.snakeyaml\.(?:scanner\.ScannerException|parser\.ParserException)|while (?:scanning|parsing) a (?:simple key|block mapping|plain scalar|quoted scalar)|InvalidConfigurationException|nightconfig\.core\.io\.ParsingException|Failed loading config file (?P<file>\S+)`),
		Details: []*regexp.Regexp{re(`Could not load '?(?P<file>[\w./\-]+\.(?:yml|yaml|toml|json))`)},
	},

	// ---- mods and plugins ----
	{
		ID: "mod_missing_dep", Priority: 95, Permanent: true,
		Title:   "A mod needs {dep|another mod}, which is missing",
		Explain: "{mod|A mod} needs {dep|another mod} to run, and it is not installed.",
		Fix:     "Install {dep|the missing mod} in a version that matches (Plugins tab, or upload it to mods/), or remove {mod|the mod that needs it}.",
		Pattern: re(`Mod '(?P<mod>[^']+)' \([^)\n]*\) \S+ requires (?:any version|version [^\n]*?) of (?:mod )?'?(?P<dep>[^'\n,]+?)'?(?: \([^)\n]*\))?, which is missing!`),
	},
	{
		ID: "mod_wrong_dep", Priority: 95, Permanent: true,
		Title:   "A mod needs another version of {dep|a mod}",
		Explain: "{mod|A mod} needs {want|another version} of {dep|a mod}, but {have|another version} is installed.",
		Fix:     "Install the version of {dep|the mod} that {mod|the mod} asks for, or a version of {mod|the mod} made for what you have.",
		Pattern: re(`Mod '(?P<mod>[^']+)' \([^)\n]*\) \S+ requires (?P<want>[^\n]*?) of '?(?P<dep>[^'\n]+?)'? \([^)\n]*\), but only the wrong version is present: (?P<have>[^!\n]+)!`),
	},
	{
		ID: "forge_missing_dep", Priority: 95, Permanent: true,
		Title:   "A mod needs {dep|another mod}, which is missing",
		Explain: "{mod|A mod} needs the mod {dep|} ({range|any version}), and it is not installed.",
		Fix:     "Install {dep|the missing mod} in a matching version, or remove {mod|the mod that needs it}.",
		Pattern: re(`Mod ID: '(?P<dep>[^']+)', Requested by: '(?P<mod>[^']+)', Expected range: '(?P<range>[^']*)', Actual version: '\[MISSING\]'`),
	},
	{
		ID: "forge_wrong_dep", Priority: 94, Permanent: true,
		Title:   "A mod needs another version of {dep|a mod}",
		Explain: "{mod|A mod} needs {dep|a mod} in {range|another version}, but {have|another version} is installed.",
		Fix:     "Install a version of {dep|the mod} in that range, or a version of {mod|the mod} made for what you have.",
		Pattern: re(`Mod ID: '(?P<dep>[^']+)', Requested by: '(?P<mod>[^']+)', Expected range: '(?P<range>[^']*)', Actual version: '(?P<have>[^'\[][^']*)'`),
	},
	{
		ID: "mod_incompatible", Priority: 94, Permanent: true,
		Title:   "Two mods do not work together",
		Explain: "{mod|A mod} is marked as incompatible with {other|another installed mod}.",
		Fix:     "Remove one of the two, or look for versions that work together.",
		Pattern: re(`Mod '(?P<mod>[^']+)' \([^)\n]*\) \S+ is incompatible with (?P<other>[^\n!]+)`),
	},
	{
		ID: "duplicate_mod", Priority: 94, Permanent: true,
		Title:   "A mod is installed twice",
		Explain: "Two files provide the same mod ({mod|see the log}), often an old version left next to an update.",
		Fix:     "Delete the older file from mods/ and start again.",
		Pattern: re(`(?i:found (?:\d+ )?duplicate mods?)|Duplicate mods found|Remove one of the duplicate mods`),
		Details: []*regexp.Regexp{re(`Mod ID: '(?P<mod>[\w\-]+)' from mod files`)},
	},
	{
		ID: "client_only_mod", Priority: 93, Permanent: true,
		Title:   "A client-only mod is installed on the server",
		Explain: "A mod made only for the game client (menus, rendering, minimaps, shaders) tried to load client code, which a server does not have.",
		Fix:     "Remove {mod|the client-only mod} from mods/. Mod pages say whether a mod is needed on the server.",
		Pattern: re(`for invalid dist DEDICATED_SERVER|in environment type SERVER|Environment type SERVER is not supported|net/minecraft/client/[\w/$]+ for invalid dist`),
	},
	{
		ID: "mixin_injection", Priority: 90, Permanent: true,
		Title:   "A mod does not fit this Minecraft or loader version",
		Explain: "{mod|A mod} changes Minecraft's code (a mixin) and could not find the code it expects. It was made for another Minecraft version, or another mod changed the same place.",
		Fix:     "Update {mod|the mod} to a version for this Minecraft version, or remove it. If it is current, another mod that changes the same thing may clash with it.",
		Pattern: re(`Mixin \[[^\]\n]+\] from (?:mod|phase \[[^\]\n]+\] in config \[[^\]\n]+\] FROM mod) (?P<mod>[\w\-]+) failed injection check|Mixin apply for mod (?P<mod2>[\w\-]+) failed`),
		Derive: func(v map[string]string) {
			if v["mod"] == "" {
				v["mod"] = v["mod2"]
			}
		},
	},
	{
		ID: "mixin_generic", Priority: 80, Permanent: true,
		Title:   "A mod could not apply its changes to Minecraft",
		Explain: "A mixin of {mod|a mod} failed to apply. The mod does not fit this Minecraft or mod loader version, or clashes with another mod.",
		Fix:     "Update or remove {mod|the mod named in the mixin config}.",
		Pattern: re(`MixinApplyError|InvalidMixinException|InvalidInjectionException|Critical injection failure|MixinTransformerError`),
		Details: []*regexp.Regexp{re(`from mod (?P<mod>[a-z0-9_\-]+)`), re(`(?P<mod>[a-z0-9_\-]+)\.mixins\.json`)},
	},
	{
		ID: "mod_load_failed", Priority: 82, Permanent: true,
		Title:   "A mod failed to load",
		Explain: "{name|A mod} ({mod|}) threw an error while loading.",
		Fix:     "Update {name|the mod}, check that its dependencies are installed, or remove it.",
		Pattern: re(`(?P<name>[^\n(\t]+?) \((?P<mod>[a-z0-9_]+)\) has failed to load correctly`),
	},
	{
		ID: "fabric_entrypoint", Priority: 82, Permanent: true,
		Title:   "A mod failed to start",
		Explain: "{mod|A mod} threw an error in its start-up code.",
		Fix:     "Update {mod|the mod}, check its dependencies, or remove it.",
		Pattern: re(`Could not execute entrypoint stage '\w+' due to errors, provided by '(?P<mod>[\w\-]+)'`),
	},
	{
		ID: "mod_loading_failed", Priority: 60, Permanent: true,
		Title:   "Mod loading failed",
		Explain: "The mod loader stopped while loading mods. The lines above name the mods involved.",
		Fix:     "Read the mod names in the log, then update, add or remove those mods.",
		Pattern: re(`Mod [Ll]oading has failed|ModLoadingException|Mod resolution failed|Incompatible mods? (?:found|set)!`),
	},
	{
		ID: "async_access", Priority: 56,
		Title:   "A plugin used the world from the wrong thread",
		Explain: "A plugin changed the world ({what|asynchronously}) from a background thread. Minecraft only allows that from the main thread, so the server stopped it.",
		Fix:     "Update {plugin|the plugin in the stack trace}; tell its author if the newest version still does it.",
		Pattern: re(`IllegalStateException: Asynchronous (?P<what>[\w ]+?)!|Accessing LegacyRandomSource from multiple threads`),
	},
	{
		ID: "concurrent_modification", Priority: 50,
		Title:   "A plugin or mod changed a list while it was being read",
		Explain: "Usually a plugin or mod working from a background thread, or changing what it is looping over.",
		Fix:     "Update the plugin or mod in the stack trace; tell its author if the newest version still does it.",
		Pattern: re(`java\.util\.ConcurrentModificationException`),
	},
	{
		ID: "stack_overflow", Priority: 50,
		Title:   "Endless recursion (stack overflow)",
		Explain: "Some code called itself until the thread ran out of stack: a bug in a plugin or mod, or two plugins triggering each other's events.",
		Fix:     "Update or remove the plugin or mod in the stack trace. If two plugins fire each other's events, remove one of them.",
		Pattern: re(`java\.lang\.StackOverflowError`),
	},
	{
		ID: "wrong_version_api", Priority: 45,
		Title:   "A plugin or mod is made for another version",
		Explain: "Code called a method or field that does not exist in this server version. The plugin or mod was built for another Minecraft or server version.",
		Fix:     "Install the version of the plugin or mod made for this Minecraft version.",
		Pattern: re(`java\.lang\.(?:NoSuchMethodError|NoSuchFieldError|AbstractMethodError|IncompatibleClassChangeError)`),
	},
	{
		ID: "missing_class", Priority: 40,
		Title:   "Missing code ({cls|a class})",
		Explain: "Code needed {cls|a class} that is not there: a missing dependency, a plugin or mod for another version, or a damaged jar.",
		Fix:     "Install the dependency the plugin or mod asks for, or a version made for this server.",
		Pattern: re(`java\.lang\.(?:NoClassDefFoundError|ClassNotFoundException): (?P<cls>[\w./$]+)`),
	},

	// ---- plugin problems the server usually survives ----
	{
		ID: "plugin_missing_dep", Priority: 22, Minor: true,
		Title:   "A plugin needs {dep|another plugin}",
		Explain: "{plugin|A plugin} did not load because {dep|a plugin it needs} is missing.",
		Fix:     "Install {dep|the missing plugin} (Plugins tab), or remove {plugin|the plugin}.",
		Pattern: re(`Unknown/missing dependency plugins: \[(?P<dep>[^\]\n]+)\]\. Please download and install these plugins to run '(?P<plugin>[^'\n]+)'`),
	},
	{
		ID: "plugin_api_version", Priority: 21, Minor: true,
		Title:   "A plugin is made for a newer server",
		Explain: "A plugin asks for API version {api|}, which this server does not have, so it did not load.",
		Fix:     "Install the plugin's version for this Minecraft version, or update the server.",
		Pattern: re(`Unsupported API version (?P<api>[\d.]+)`),
		Details: []*regexp.Regexp{re(`Could not load '?plugins/(?P<plugin>[^/'\s]+?)\.jar`)},
	},
	{
		ID: "plugin_enable", Priority: 20, Minor: true,
		Title:   "{plugin|A plugin} failed to start",
		Explain: "{plugin|A plugin} threw an error while enabling and is turned off until the next start.",
		Fix:     "Update {plugin|the plugin} to a version for this Minecraft version and check its config.",
		Pattern: re(`Error occurred while enabling (?P<plugin>[^\s(]+)`),
	},
	{
		ID: "plugin_event", Priority: 18, Minor: true,
		Title:   "{plugin|A plugin} failed on an event",
		Explain: "{plugin|A plugin} threw an error while handling {event|an event}.",
		Fix:     "Update {plugin|the plugin}; if the newest version still does it, tell its author.",
		Pattern: re(`Could not pass event (?P<event>\w+) to (?P<plugin>[^\s]+)`),
	},
	{
		ID: "plugin_duplicate", Priority: 17, Minor: true,
		Title:   "{plugin|A plugin} is installed twice",
		Explain: "Two jars in plugins/ have the same plugin name; only one of them loads.",
		Fix:     "Delete the older jar from plugins/.",
		Pattern: re("Ambiguous plugin name [`']?(?P<plugin>[^'`\\s]+)[`']? for files"),
	},
}
