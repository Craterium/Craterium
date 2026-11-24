package limbo

// Releases whose data generator has no packet report (it arrived in 1.21).
// Taken from PrismarineJS minecraft-data 3.119.0 (protocol.json), which matches
// Mojang's reports for every release they both cover.
func init() {
	protocols[766] = IDs{Versions: "1.20.5, 1.20.6", LoginOK: 0x02, LoginAck: 0x03, Disconnect: 0x02, KeepAlive: 0x04, KeepAliveAck: 0x04, Transfer: 0x0B, ShowDialog: -1, ClearDialog: -1}
}
