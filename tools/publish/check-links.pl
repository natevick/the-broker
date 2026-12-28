use strict;
use warnings;
use Encode qw(decode_utf8 encode_utf8);
use File::Find;

my $top = shift // die "usage: check-links.pl <folder>\n";
chdir $top or die "check-links: $top: $!\n";

my (%here, @pages);
find({ no_chdir => 1, wanted => sub {
    (my $path = $_) =~ s{^\./}{};
    if ($path eq '.git') { $File::Find::prune = 1; return }
    $here{$path} = 1;
    push @pages, $path if -f $_ && $path =~ /\.md$/;
} }, '.');
$here{''} = 1;

sub prose {
    my ($page) = @_;
    open my $in, '<', $page or die "check-links: $page: $!\n";
    my ($fence, @lines) = ('');
    while (my $line = <$in>) {
        $line = decode_utf8($line);
        if ($line =~ /^\s*(`{3,}|~{3,})/) {
            my $mark = $1;
            if (!$fence) { $fence = $mark }
            elsif (index($mark, $fence) == 0) { $fence = '' }
            $line = "\n";
        } elsif ($fence) {
            $line = "\n";
        }
        push @lines, $line;
    }
    close $in;
    return @lines;
}

my %anchors;
sub anchors {
    my ($page) = @_;
    return $anchors{$page} if $anchors{$page};
    my (%found, %seen);
    for my $line (prose($page)) {
        $found{$1} = 1 while $line =~ /<a\s+(?:name|id)="([^"]+)"/g;
        next unless $line =~ /^ {0,3}#{1,6}\s+(.*?)\s*#*\s*$/;
        my $slug = lc $1;
        $slug =~ s/!?\[([^\]]*)\]\([^)]*\)/$1/g;
        $slug =~ s/[^\w\- ]//g;
        $slug =~ s/ /-/g;
        my $count = $seen{$slug}++;
        $found{ $count ? "$slug-$count" : $slug } = 1;
    }
    return $anchors{$page} = \%found;
}

sub resolve {
    my ($page, $target) = @_;
    my @parts = $target =~ m{^/} ? () : split m{/}, $page;
    pop @parts;
    for my $part (split m{/}, $target) {
        next if $part eq '' || $part eq '.';
        if ($part eq '..') { return undef unless @parts; pop @parts; next }
        push @parts, $part;
    }
    return join '/', @parts;
}

my ($links, $dead) = (0, 0);
for my $page (sort @pages) {
    my $number = 0;
    for my $line (prose($page)) {
        $number++;
        (my $text = $line) =~ s/(`+)(?!`).*?(?<!`)\1(?!`)/`/g;
        my @targets;
        push @targets, defined $1 ? $1 : $2 while $text =~ /\]\(\s*(?:<([^>]*)>|([^\s)]+))/g;
        push @targets, defined $1 ? $1 : $2 if $text =~ /^ {0,3}\[[^\]]+\]:\s*(?:<([^>]*)>|(\S+))/;
        for my $target (@targets) {
            next if $target =~ m{^(?:[A-Za-z][A-Za-z0-9+.-]*:|//)};
            $links++;
            my ($path, $anchor) = split /#/, $target, 2;
            $path =~ s/%([0-9A-Fa-f]{2})/chr hex $1/ge;
            my $file = $path eq '' ? $page : resolve($page, encode_utf8($path));
            my $why;
            if (!defined $file || !$here{$file}) { $why = 'no such file' }
            elsif (defined $anchor && $anchor ne '' && $file =~ /\.md$/ && !anchors($file)->{$anchor}) { $why = 'no such heading' }
            next unless $why;
            $dead++;
            print STDERR encode_utf8("  $page:$number: $target ($why)\n");
        }
    }
}
print "$links links checked\n" unless $dead;
exit($dead ? 1 : 0);
