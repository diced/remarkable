package wire

// A descriptor batch is the concatenation of immutable ciphertext objects in
// request order. Endpoints know each padded length from the signed manifest.
const MaxBatchObjects = 16
const MaxBatchObjectBytes = 64 << 10
const MaxBatchRevisions = 64
