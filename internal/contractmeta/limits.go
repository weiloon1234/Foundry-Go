package contractmeta

// MaxDocumentBytes bounds a serialized contract and the prepared response bodies retained by a router.
const MaxDocumentBytes = 16 << 20

// MaxDeclarations bounds an HTTP operation or error catalogue.
const MaxDeclarations = 4096
