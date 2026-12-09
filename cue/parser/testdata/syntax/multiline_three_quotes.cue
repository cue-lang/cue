// versions: v0.8.0..v0.18.0; outcome: ok
// versions: v0.19.0..; outcome: error 4:10: three quotes in a multiline string: closing quotes need a line of their own; escape a quote (\""") to include them
x: """
	He said """ and left.
	"""
