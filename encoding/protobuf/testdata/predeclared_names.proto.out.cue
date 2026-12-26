package predeclarednames

// Fields may be named like the predeclared CUE types
// which other fields of the message use.
#Shadowed: {
	string?: string_1 @protobuf(1,string)
	bytes?:  bytes_1  @protobuf(2,bytes)

	// These wrongly refer to the fields above, not to the CUE types.
	wrappedString?: null | string @protobuf(3,google.protobuf.StringValue,name=wrapped_string)
	wrappedBytes?:  null | bytes  @protobuf(4,google.protobuf.BytesValue,name=wrapped_bytes)
	any?: {
		// A URL/resource name that uniquely identifies the type of the serialized protocol buffer message. This string must contain at least one "/" character. The last segment of the URL's path must represent the fully qualified name of the type (as in `type.googleapis.com/google.protobuf.Duration`). The name should be in a canonical form (e.g., leading "." is not accepted).
		// The remaining fields of this object correspond to fields of the proto messsage. If the embedded message is well-known and has a custom JSON representation, that representation is assigned to the 'value' field.
		"@type": string
	} @protobuf(5,google.protobuf.Any)
	bools?: {[string]: bool} @protobuf(6,map[string]bool)

	#Nested: {
		wrappedString?: null | string @protobuf(1,google.protobuf.StringValue,name=wrapped_string)
	}
}

let string_1 = string

let bytes_1 = bytes
