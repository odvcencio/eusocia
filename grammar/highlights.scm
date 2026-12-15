; Eusocia highlight query
; Node types and anonymous tokens mirror grammar/eusocia.grammar.

(line_comment) @comment

(string) @string
(multiline_string) @string
(raw_multiline_string) @string
(raw_heredoc) @string.special
(raw_command) @string.special

(integer) @number
(decimal) @number
(duration) @number
(byte_size) @number
(money) @number

(boolean) @constant.builtin
"true" @constant.builtin
"false" @constant.builtin
"null" @constant.builtin

(type_expr) @type
(type_expr name: (qualified_name) @type)

(identifier) @variable
(typed_param name: (identifier) @variable.parameter)
(for_decl item: (identifier) @variable)

(invocation_or_ref name: (qualified_name) @function)
(ident_or_attr_stmt head: (qualified_name) @function)
(call_or_ref name: (qualified_name) @function)
(fn_decl name: (identifier) @function)
(template_decl name: (identifier) @function)
(use_decl source: (qualified_name) @module)

(ident_or_attr_stmt head: (qualified_name) @property (attribute_tail))
(named_argument name: (identifier) @property)

"use" @keyword
"target" @keyword
"param" @keyword
"let" @keyword
"defaults" @keyword
"template" @keyword
"fn" @keyword
"for" @keyword
"for_each" @keyword
"in" @keyword
"as" @keyword
"after" @keyword
"retry" @keyword
"backoff" @keyword
"fallback" @keyword
"loop" @keyword
"until" @keyword

"|>" @operator
"||" @operator
"&&" @operator
"==" @operator
"!=" @operator
"<" @operator
">" @operator
"<=" @operator
">=" @operator
"!" @operator
"->" @operator
"=" @operator
"." @operator

"{" @punctuation.bracket
"}" @punctuation.bracket
"(" @punctuation.bracket
")" @punctuation.bracket
"[" @punctuation.bracket
"]" @punctuation.bracket
"," @punctuation.delimiter
":" @punctuation.delimiter
