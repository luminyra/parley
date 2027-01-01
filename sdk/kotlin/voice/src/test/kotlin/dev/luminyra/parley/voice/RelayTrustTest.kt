package dev.luminyra.parley.voice

import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.currentTime
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

@OptIn(ExperimentalCoroutinesApi::class)
class RelayTrustTest {
    @Test fun onlyEncryptedRelaysAreAsked() {
        assertEquals(RelayHost("turn.example", 443), RelayHost.of("turns:turn.example:443?transport=tcp"))
        assertEquals(RelayHost("turn.example", 5349), RelayHost.of("turns:turn.example"))
        for (url in listOf("turn:turn.example:3478", "stun:turn.example", "turns:", "turns:turn.example:70000")) {
            assertNull(url, RelayHost.of(url))
        }
    }

    @Test fun onlyCertificatesTheSystemVerifiedAreAccepted() = runTest {
        var asked = 0
        val trust = RelayTrust { host -> if (host.name == "bad.example") null else byteArrayOf((++asked).toByte()) }
        val urls = listOf("turns:turn.example:443", "turn:turn.example:3478")
        assertFalse(trust.verify(byteArrayOf(1)))
        trust.prepareUrls(urls)
        trust.prepareUrls(urls)
        assertEquals(1, asked)
        assertTrue(trust.verify(byteArrayOf(1)))
        // 证书换了：这次不认，下次重新验。
        assertFalse(trust.verify(byteArrayOf(2)))
        trust.prepareUrls(urls)
        assertTrue(trust.verify(byteArrayOf(2)))
        assertFalse(trust.verify(byteArrayOf(1)))
        trust.prepareUrls(listOf("turns:bad.example"))
        assertFalse(trust.verify(byteArrayOf()))
    }

    @Test fun gatheringDoesNotWaitForDeadInterfaces() = runTest {
        Gathering().await()
        assertEquals(3_000, currentTime)
        val relayed = Gathering()
        launch { relayed.candidate("candidate:1 1 udp 1 192.0.2.1 9 typ relay") }
        relayed.await()
        assertEquals(3_200, currentTime)
        val done = Gathering()
        done.complete()
        done.await()
        assertEquals(3_200, currentTime)
    }
}
