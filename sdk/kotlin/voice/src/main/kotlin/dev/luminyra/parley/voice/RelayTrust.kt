package dev.luminyra.parley.voice

import java.io.IOException
import java.net.InetSocketAddress
import java.net.Socket
import java.net.URI
import javax.net.ssl.SSLSocket
import javax.net.ssl.SSLSocketFactory
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import org.webrtc.PeerConnection
import org.webrtc.SSLCertificateVerifier

internal data class RelayHost(val name: String, val port: Int) {
    companion object {
        /** 只认 turns:，其它地址不用证书。 */
        fun of(url: String): RelayHost? {
            if (!url.startsWith("turns:", ignoreCase = true)) return null
            val uri = runCatching { URI("turns://" + url.drop(6).substringBefore('?')) }.getOrNull() ?: return null
            val name = uri.host?.trim('[', ']')?.takeIf { it.isNotEmpty() } ?: return null
            val port = if (uri.port == -1) 5349 else uri.port
            return RelayHost(name, port).takeIf { port in 1..65535 }
        }
    }
}

/**
 * 中继（turns:）的证书交给系统验证。WebRTC 只认编译时带上的少数根证书，不含 Let's Encrypt，
 * 又只把站点证书交给验证器，缺了中间证书没法单独验。所以先由系统连一次中继，
 * 证书链和域名都验过，记下它的站点证书；WebRTC 连接时只认记下的这些。
 */
internal class RelayTrust(private val ask: suspend (RelayHost) -> ByteArray? = ::relayCertificate) : SSLCertificateVerifier {
    private val asking = Mutex()
    private val known = mutableMapOf<RelayHost, ByteArray>()

    /** 收集候选之前叫。验过的不再连；没验过就照常继续，那个中继会连不上。 */
    suspend fun prepare(ice: List<PeerConnection.IceServer>) = prepareUrls(ice.flatMap { it.urls })

    suspend fun prepareUrls(urls: List<String>) {
        val hosts = urls.mapNotNull(RelayHost::of).toSet()
        if (hosts.isEmpty()) return
        asking.withLock {
            val missing = synchronized(known) { hosts - known.keys }
            coroutineScope { missing.map { host -> async { host to ask(host) } }.awaitAll() }.forEach { (host, found) ->
                if (found != null) synchronized(known) { known[host] = found }
            }
        }
    }

    /** 在 WebRTC 的网络线程上叫，不能等。证书换过就忘掉旧的，下次连接前重新验。 */
    override fun verify(certificate: ByteArray): Boolean = synchronized(known) {
        known.values.any { it.contentEquals(certificate) }.also { if (!it) known.clear() }
    }

    companion object { val shared = RelayTrust() }
}

/** 系统验过的站点证书。连不上、验不过都返回空。 */
private suspend fun relayCertificate(host: RelayHost): ByteArray? = withContext(Dispatchers.IO) {
    try {
        Socket().use { plain ->
            plain.connect(InetSocketAddress(host.name, host.port), 3_000)
            plain.soTimeout = 3_000
            val factory = SSLSocketFactory.getDefault() as SSLSocketFactory
            (factory.createSocket(plain, host.name, host.port, true) as SSLSocket).use { socket ->
                // 裸的 SSLSocket 默认不核对域名。
                socket.sslParameters = socket.sslParameters.apply { endpointIdentificationAlgorithm = "HTTPS" }
                socket.startHandshake()
                socket.session.peerCertificates.first().encoded
            }
        }
    } catch (_: IOException) {
        null
    }
}

/**
 * 等候选收集完。手机上常有走不通的网卡（VPN、虚拟网卡），要等几十秒才算失败，
 * 所以有了中继地址就只再等一小会儿，一直没有也最多等 3 秒。
 */
internal class Gathering {
    private val relay = CompletableDeferred<Unit>()
    private val complete = CompletableDeferred<Unit>()

    fun candidate(sdp: String) { if (" typ relay" in sdp) relay.complete(Unit) }
    fun complete() { complete.complete(Unit) }

    suspend fun await() {
        withTimeoutOrNull(3_000) {
            coroutineScope {
                val soon = launch { relay.await(); delay(200); complete.complete(Unit) }
                complete.await()
                soon.cancel()
            }
        }
    }
}
