package dev.luminyra.parley.voice

/** 仅记录与自动订阅默认值不同的选择；节点分配的轨道 ID 只在该轨存续期间有效。 */
internal class SubscriptionChoices(private val automatic: Boolean) {
    private var identity: String? = null
    private val overrides = mutableSetOf<String>()
    private val preferredLayers = mutableMapOf<String, MeetingVideoLayer>()
    private var liveTracks = emptySet<String>()

    fun join(asIdentity: String) {
        if (identity != asIdentity) clear()
        identity = asIdentity
    }

    fun set(id: String, enabled: Boolean) {
        if (!enabled) preferredLayers.remove(id)
        if (enabled == automatic) overrides.remove(id) else overrides.add(id)
    }

    fun wants(id: String): Boolean = automatic != (id in overrides)

    fun preferred(id: String) = preferredLayers[id]
    fun prefer(id: String, layer: MeetingVideoLayer?) {
        if (layer == null) preferredLayers.remove(id) else preferredLayers[id] = layer
    }
    fun layer(track: MeetingTrack, automaticTarget: MeetingVideoLayer = MeetingVideoLayer.High): MeetingVideoLayer? = (preferredLayers[track.id] ?: automaticTarget).takeIf { it in track.layers }

    fun retain(live: Set<String>) {
        liveTracks = live
        overrides.retainAll(live)
        preferredLayers.keys.retainAll(live)
    }

    fun stopIfKnown(id: String): Boolean {
        if (id !in liveTracks) return false
        set(id, false)
        return true
    }

    fun clear() {
        identity = null
        overrides.clear()
        preferredLayers.clear()
        liveTracks = emptySet()
    }
}
