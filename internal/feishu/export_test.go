package feishu

// PrepareDigest lets recovery tests stop at the durable boundary before transport.
var PrepareDigest = prepareDigest

// DeliverDigest runs one delivery tick at a controlled time without a live transport.
var DeliverDigest = (*Bridge).deliverDigest

// DeliverNext sends a committed outbox entry without reading newer collection tables.
var DeliverNext = (*Bridge).deliverNext
