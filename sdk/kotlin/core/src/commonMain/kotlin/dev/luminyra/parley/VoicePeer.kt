package dev.luminyra.parley

import kotlinx.coroutines.channels.ReceiveChannel

enum class PeerEvent { Connected, Disconnected, Failed, MicrophoneFailed }

/** 平台的媒体实现：一次连接一个，用完即关，不复用。 */
interface VoicePeer {
    val events: ReceiveChannel<PeerEvent>

    /** 建一条双向音频并收集完 ICE 才返回（不做 trickle）。此时不得采集。 */
    suspend fun offer(): String

    suspend fun accept(answer: String)

    /** 关闭时要真正停止采集，不只是发静音。 */
    suspend fun microphone(on: Boolean)

    /** 现在有没有对方的声音。协议没有对方在场的通知，只能看收到的音频。 */
    suspend fun hearing(): Boolean

    /** 释放全部媒体资源。[offer] 没调过或失败了也会调。 */
    suspend fun close()
}

fun interface PeerFactory {
    fun create(): VoicePeer
}
