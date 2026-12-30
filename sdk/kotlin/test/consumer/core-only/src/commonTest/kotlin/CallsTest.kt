package consumer

import dev.luminyra.parley.End
import dev.luminyra.parley.Phase
import dev.luminyra.parley.TicketAnswer
import dev.luminyra.parley.VoiceCall
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.coroutines.Continuation
import kotlin.coroutines.EmptyCoroutineContext
import kotlin.coroutines.startCoroutine

class CallsTest {
    /** 真的执行一遍发布出来的字节码，运行时依赖缺了会在这里报错。 */
    @Test fun runsPublishedCode() {
        val call = VoiceCall(
            { TicketAnswer.Denied(End.Removed) }, { error("不该建连接") }, { _, _ -> error("不该连信令") }, microphone = true,
        )
        var result: Result<End>? = null
        suspend { join(call) }.startCoroutine(Continuation(EmptyCoroutineContext) { result = it })
        assertEquals(End.Removed, result?.getOrThrow())
        assertEquals(Phase.Finished, watch(call).value.phase)
    }
}
