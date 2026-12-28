package dev.luminyra.parley

import kotlinx.coroutines.Job
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.launch

/** 能从外面掐断的信令，模拟断网。 */
class CuttableSignals(private val real: Signals) : Signals {
    @Volatile var opened = 0
        private set
    @Volatile private var current: Job? = null

    override suspend fun open(url: String, use: suspend SignalLink.() -> Unit) = coroutineScope {
        val job = launch { real.open(url, use) }
        current = job
        opened++
        job.join()
    }

    fun cut() {
        current?.cancel()
    }
}
