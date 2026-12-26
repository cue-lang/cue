package optionquoting

// The quoting of an option in an attribute must not be ended early
// by the contents of the option.
#Options: {
	plain?:         string @protobuf(1,string,#"(foo)="bar""#)
	quote?:         string @protobuf(2,string,#"(foo)="a\"b""#)
	backslashHash?: string @protobuf(3,string,name=backslash_hash,##"(foo)="a\\#b""##)

	// These wrongly use too few hashes, so that the option ends early.
	quoteHash?:   string @protobuf(4,string,name=quote_hash,#"(foo)="a\"#b""#)
	quoteHashes?: string @protobuf(5,string,name=quote_hashes,##"(foo)="a\"##b\\#c""##)
}
