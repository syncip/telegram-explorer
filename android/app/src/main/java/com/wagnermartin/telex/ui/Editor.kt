package com.wagnermartin.telex.ui

import com.wagnermartin.telex.data.Node

private val EDITABLE = Regex(
    """.*\.(txt|text|md|markdown|mdx|rst|adoc|org|tex|bib|csv|tsv|log|json|jsonc|json5|jsonl|ya?ml|toml|ini|cfg|conf|env|properties|xml|xsd|xsl|html?|css|scss|sass|less|js|mjs|cjs|jsx|ts|tsx|vue|svelte|astro|go|mod|py|sh|bash|zsh|fish|ps1|psm1|bat|cmd|sql|c|cc|cpp|cxx|h|hpp|cs|java|kt|kts|gradle|groovy|swift|dart|rs|php|rb|pl|lua|r|jl|ex|exs|hs|scala|clj|proto|graphql|tf|nginx|service|diff|patch|srt|vtt|ics|vcf|canvas|base|gitignore|gitattributes|gitmodules|dockerignore|editorconfig|npmrc)""",
    RegexOption.IGNORE_CASE,
)
private val EDITABLE_NAME = Regex("""\.env(\..*)?|dockerfile|makefile|cmakelists\.txt|caddyfile|readme|license|changelog""", RegexOption.IGNORE_CASE)

/** The largest file the live editor opens, as in the web interface. */
const val EDIT_LIMIT = 5L shl 20

/** Notes, data and code files that open in the live editor (EditorActivity). */
fun editable(n: Node) = !n.isDir && (EDITABLE.matches(n.name) || EDITABLE_NAME.matches(n.name))
